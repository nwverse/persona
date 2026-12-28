package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.selection.selectable
import androidx.compose.foundation.selection.selectableGroup
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.TextField
import persona.spacepro.R
import persona.spacepro.state.HubRosterItem
import persona.spacepro.state.SpatialHubRosterPolicy
import persona.spacepro.state.SpatialHubRosterState

/**
 * Relaxed, default-collapsed Cloud Crystal multi-hub roster card for switching paired hubs,
 * renaming labels, managing alternate endpoints, and safely confirming hub removal.
 * Displays strictly non-secret metadata ([HubRosterItem]) — never bearer tokens.
 *
 * Intentionally kept unmounted on governed `SettingsPane.kt` until registered in
 * `spec/ui-governance/slots.json` per Super Rule 7.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialHubRosterSection(
    roster: SpatialHubRosterState,
    onSwitchHub: (String) -> Unit,
    onRenameHub: (String, String) -> Unit,
    onSelectRoute: (String, Int) -> Unit,
    onAddRoute: (String, String) -> Unit,
    onRemoveRoute: (String, String) -> Unit,
    onRemoveHub: (String) -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    var renamingHubId by remember { mutableStateOf<String?>(null) }
    var renameDraft by remember { mutableStateOf("") }
    var addingRouteHubId by remember { mutableStateOf<String?>(null) }
    var routeDraft by remember { mutableStateOf("") }
    var routeErrorRes by remember { mutableStateOf<Int?>(null) }
    var pendingRemoveHubId by remember { mutableStateOf<String?>(null) }

    // Clear stale edits or confirmation prompts whenever their target hub disappears externally
    // or reaches route capacity so a reintroduced identical hub ID never inherits stale actions.
    LaunchedEffect(roster.items) {
        if (renamingHubId != null && roster.items.none { it.hubId == renamingHubId }) {
            renamingHubId = null
            renameDraft = ""
        }
        val addTarget = addingRouteHubId?.let { id -> roster.items.firstOrNull { it.hubId == id } }
        if (addingRouteHubId != null && addTarget == null) {
            addingRouteHubId = null
            routeDraft = ""
            routeErrorRes = null
        } else if (addTarget != null && addTarget.routes.size >= SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB) {
            // Preserve the draft and surface the explicit capacity error instead of closing silently.
            routeErrorRes = R.string.spacepro_hub_roster_route_limit
        }
        if (pendingRemoveHubId != null && roster.items.none { it.hubId == pendingRemoveHubId }) {
            pendingRemoveHubId = null
        }
    }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .spatialCompactHitTarget()
                .clickable(role = Role.Button) { expanded = !expanded },
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = stringResource(R.string.spacepro_hub_roster_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_hub_roster_count, roster.items.size),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 1,
                )
            }
            Text(
                text = stringResource(
                    if (expanded) R.string.spacepro_hub_roster_collapse
                    else R.string.spacepro_hub_roster_expand,
                ),
                style = spatialMetaStyle(),
                color = palette.primaryInk,
                maxLines = 1,
            )
        }

        if (expanded) {
            if (roster.items.isEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_hub_roster_empty),
                    style = spatialBodyStyle(),
                    color = palette.secondaryInk,
                )
            } else {
                roster.items.forEach { item ->
                    val isActive = item.hubId == roster.activeHubId
                    HubRosterEntryRow(
                        item = item,
                        isActive = isActive,
                        isRenaming = renamingHubId == item.hubId,
                        renameDraft = renameDraft,
                        isAddingRoute = addingRouteHubId == item.hubId,
                        routeDraft = routeDraft,
                        routeErrorRes = if (addingRouteHubId == item.hubId) routeErrorRes else null,
                        isConfirmingRemove = pendingRemoveHubId == item.hubId,
                        onSwitch = { onSwitchHub(item.hubId) },
                        onStartRename = {
                            renamingHubId = item.hubId
                            renameDraft = item.label
                            addingRouteHubId = null
                            routeErrorRes = null
                            pendingRemoveHubId = null
                        },
                        onRenameDraftChange = { renameDraft = it },
                        onSaveRename = {
                            if (roster.items.any { it.hubId == item.hubId }) {
                                onRenameHub(item.hubId, SpatialHubRosterPolicy.sanitizeLabel(renameDraft))
                            }
                            renamingHubId = null
                            renameDraft = ""
                        },
                        onCancelRename = {
                            renamingHubId = null
                            renameDraft = ""
                        },
                        onSelectRoute = { idx -> onSelectRoute(item.hubId, idx) },
                        onStartAddRoute = {
                            addingRouteHubId = item.hubId
                            routeDraft = ""
                            routeErrorRes = null
                            renamingHubId = null
                            pendingRemoveHubId = null
                        },
                        onRouteDraftChange = {
                            routeDraft = it
                            routeErrorRes = null
                        },
                        onSaveRoute = {
                            val current = roster.items.firstOrNull { it.hubId == item.hubId }
                            val normalized = SpatialHubRosterPolicy.normalizeManualRoute(routeDraft)
                            when {
                                current == null -> {
                                    addingRouteHubId = null
                                    routeDraft = ""
                                    routeErrorRes = null
                                }
                                normalized == null -> {
                                    routeErrorRes = R.string.spacepro_hub_roster_route_invalid
                                }
                                current.routes.size >= SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB -> {
                                    routeErrorRes = R.string.spacepro_hub_roster_route_limit
                                }
                                current.routes.any {
                                    SpatialHubRosterPolicy.routeDedupeKey(it) ==
                                        SpatialHubRosterPolicy.routeDedupeKey(normalized)
                                } -> {
                                    routeErrorRes = R.string.spacepro_hub_roster_route_duplicate
                                }
                                else -> {
                                    onAddRoute(item.hubId, normalized)
                                    addingRouteHubId = null
                                    routeDraft = ""
                                    routeErrorRes = null
                                }
                            }
                        },
                        onCancelAddRoute = {
                            addingRouteHubId = null
                            routeDraft = ""
                            routeErrorRes = null
                        },
                        onRemoveRoute = { url -> onRemoveRoute(item.hubId, url) },
                        onRequestRemove = {
                            pendingRemoveHubId = item.hubId
                            renamingHubId = null
                            addingRouteHubId = null
                            routeErrorRes = null
                        },
                        onConfirmRemove = {
                            if (roster.items.any { it.hubId == item.hubId }) {
                                onRemoveHub(item.hubId)
                            }
                            pendingRemoveHubId = null
                        },
                        onCancelRemove = { pendingRemoveHubId = null },
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun HubRosterEntryRow(
    item: HubRosterItem,
    isActive: Boolean,
    isRenaming: Boolean,
    renameDraft: String,
    isAddingRoute: Boolean,
    routeDraft: String,
    routeErrorRes: Int?,
    isConfirmingRemove: Boolean,
    onSwitch: () -> Unit,
    onStartRename: () -> Unit,
    onRenameDraftChange: (String) -> Unit,
    onSaveRename: () -> Unit,
    onCancelRename: () -> Unit,
    onSelectRoute: (Int) -> Unit,
    onStartAddRoute: () -> Unit,
    onRouteDraftChange: (String) -> Unit,
    onSaveRoute: () -> Unit,
    onCancelAddRoute: () -> Unit,
    onRemoveRoute: (String) -> Unit,
    onRequestRemove: () -> Unit,
    onConfirmRemove: () -> Unit,
    onCancelRemove: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.controlFill)
            .border(
                SpatialTokens.Hairline,
                if (isActive) palette.accentFill else palette.subtleBorder,
                RoundedCornerShape(SpatialTokens.ControlRadius),
            )
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.InlineBannerPaddingVertical),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = item.effectiveLabel,
                    style = spatialBodyStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = item.displayEndpoint,
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (isActive) {
                Box(
                    modifier = Modifier
                        .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                        .background(palette.accentFill)
                        .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_hub_roster_active_badge),
                        style = spatialMetaStyle(),
                        color = palette.onAccent,
                        maxLines = 1,
                    )
                }
            } else {
                Button(
                    onClick = onSwitch,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_hub_roster_switch),
                        style = spatialMetaStyle(),
                        maxLines = 1,
                    )
                }
            }
        }

        if (item.routes.isNotEmpty()) {
            FlowRow(
                modifier = Modifier.selectableGroup(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
            ) {
                item.routes.forEachIndexed { index, routeUrl ->
                    val selected = index == item.activeRouteIndex
                    val routeLabel = SpatialHubRosterPolicy.displayRouteLabel(routeUrl, item.routes)
                    val removeDesc = stringResource(R.string.spacepro_hub_roster_remove_route_cd, routeLabel)
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap),
                    ) {
                        Box(
                            modifier = Modifier
                                .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                .background(if (selected) palette.accentFill else palette.readingInset)
                                .spatialCompactHitTarget()
                                .spatialAdaptiveHover(SpatialTokens.PillRadius)
                                .selectable(
                                    selected = selected,
                                    role = Role.RadioButton,
                                    onClick = { onSelectRoute(index) },
                                )
                                .padding(horizontal = SpatialTokens.InlineBannerPaddingVertical, vertical = SpatialTokens.TightGap),
                            contentAlignment = Alignment.Center,
                        ) {
                            Text(
                                text = routeLabel,
                                style = spatialMetaStyle(),
                                color = if (selected) palette.onAccent else palette.primaryInk,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        if (item.routes.size > 1) {
                            Box(
                                modifier = Modifier
                                    .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                    .background(palette.readingInset)
                                    .spatialCompactHitTarget()
                                    .spatialAdaptiveHover(SpatialTokens.PillRadius)
                                    .semantics { contentDescription = removeDesc }
                                    .clickable(role = Role.Button) { onRemoveRoute(routeUrl) },
                                contentAlignment = Alignment.Center,
                            ) {
                                Text(
                                    text = "×",
                                    style = spatialMetaStyle(),
                                    color = palette.primaryInk,
                                    maxLines = 1,
                                )
                            }
                        }
                    }
                }
            }
        }

        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.CompactGap),
        ) {
            Button(
                onClick = onStartRename,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
            ) {
                Text(text = stringResource(R.string.spacepro_hub_roster_rename), style = spatialMetaStyle(), maxLines = 1)
            }
            if (item.routes.size < SpatialHubRosterPolicy.MAX_ROUTES_PER_HUB) {
                Button(
                    onClick = onStartAddRoute,
                    size = ButtonDefaults.Regular,
                    modifier = Modifier.spatialCompactHitTarget(),
                ) {
                    Text(text = stringResource(R.string.spacepro_hub_roster_add_route), style = spatialMetaStyle(), maxLines = 1)
                }
            }
            Button(
                onClick = onRequestRemove,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialCompactHitTarget(),
            ) {
                Text(text = stringResource(R.string.spacepro_hub_roster_remove), style = spatialMetaStyle(), maxLines = 1)
            }
        }

        if (isRenaming) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                TextField(
                    value = renameDraft,
                    onValueChange = onRenameDraftChange,
                    singleLine = true,
                    placeholder = { Text(text = stringResource(R.string.spacepro_hub_roster_label_hint), style = spatialMetaStyle()) },
                    modifier = Modifier.weight(1f),
                )
                Button(onClick = onSaveRename, size = ButtonDefaults.Regular, modifier = Modifier.spatialCompactHitTarget()) {
                    Text(text = stringResource(R.string.spacepro_hub_roster_save), style = spatialMetaStyle(), maxLines = 1)
                }
                Button(onClick = onCancelRename, size = ButtonDefaults.Regular, modifier = Modifier.spatialCompactHitTarget()) {
                    Text(text = stringResource(R.string.spacepro_hub_roster_cancel), style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }

        if (isAddingRoute) {
            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.TightGap)) {
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.ComposerInset),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    TextField(
                        value = routeDraft,
                        onValueChange = onRouteDraftChange,
                        singleLine = true,
                        placeholder = { Text(text = stringResource(R.string.spacepro_hub_roster_route_hint), style = spatialMetaStyle()) },
                        modifier = Modifier.weight(1f),
                    )
                    Button(
                        onClick = onSaveRoute,
                        size = ButtonDefaults.Regular,
                        modifier = Modifier.spatialCompactHitTarget(),
                    ) {
                        Text(text = stringResource(R.string.spacepro_hub_roster_save), style = spatialMetaStyle(), maxLines = 1)
                    }
                    Button(onClick = onCancelAddRoute, size = ButtonDefaults.Regular, modifier = Modifier.spatialCompactHitTarget()) {
                        Text(text = stringResource(R.string.spacepro_hub_roster_cancel), style = spatialMetaStyle(), maxLines = 1)
                    }
                }
                if (routeErrorRes != null) {
                    Text(
                        text = stringResource(routeErrorRes),
                        style = spatialMetaStyle(),
                        color = palette.cautionText,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }

        if (isConfirmingRemove) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = stringResource(R.string.spacepro_hub_roster_remove_confirm),
                    style = spatialMetaStyle(),
                    color = palette.cautionText,
                    modifier = Modifier.weight(1f),
                )
                Button(onClick = onConfirmRemove, size = ButtonDefaults.Regular, modifier = Modifier.spatialCompactHitTarget()) {
                    Text(text = stringResource(R.string.spacepro_hub_roster_remove), style = spatialMetaStyle(), maxLines = 1)
                }
                Button(onClick = onCancelRemove, size = ButtonDefaults.Regular, modifier = Modifier.spatialCompactHitTarget()) {
                    Text(text = stringResource(R.string.spacepro_hub_roster_cancel), style = spatialMetaStyle(), maxLines = 1)
                }
            }
        }
    }
}
