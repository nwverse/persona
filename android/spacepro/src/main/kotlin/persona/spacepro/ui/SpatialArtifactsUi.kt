package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import persona.core.contracts.Artifact
import persona.spacepro.R
import persona.spacepro.state.SpatialArtifactsPolicy
import persona.spacepro.state.SpatialArtifactsState

/**
 * Default-collapsed standalone Cloud Crystal Artifacts browser & Sharing Site summary.
 * No nested `.verticalScroll` so it embeds cleanly inside scrolling panes.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialArtifactsSection(
    state: SpatialArtifactsState,
    onRefresh: () -> Unit,
    onRevokeArtifact: (String) -> Unit,
    onRepublishArtifact: (String) -> Unit,
    onDeleteArtifact: (String) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    var confirmDeleteId by remember(state.hubGeneration) { mutableStateOf<String?>(null) }

    LaunchedEffect(expanded) {
        if (!expanded) confirmDeleteId = null
    }
    LaunchedEffect(state.artifacts) {
        if (confirmDeleteId != null && state.artifacts.none { it.artifactId == confirmDeleteId }) {
            confirmDeleteId = null
        }
    }

    val stateDesc = stringResource(
        if (expanded) R.string.spacepro_artifacts_collapse else R.string.spacepro_artifacts_expand,
    )

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapMin, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .spatialCompactHitTarget()
                .semantics { stateDescription = stateDesc }
                .clickable(role = Role.Button, onClickLabel = stateDesc) { expanded = !expanded },
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = stringResource(R.string.spacepro_artifacts_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_artifacts_count, state.artifacts.size),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            Text(text = stateDesc, style = spatialMetaStyle(), color = palette.primaryInk)
        }

        if (expanded) {
            Button(enabled = !state.loading, onClick = onRefresh) {
                Text(stringResource(R.string.spacepro_artifacts_refresh))
            }

            state.errorKey?.let { key ->
                val msg = when (key) {
                    SpatialArtifactsPolicy.ERROR_CONFLICT -> stringResource(R.string.spacepro_artifacts_error_conflict)
                    SpatialArtifactsPolicy.ERROR_NOT_REVOKED -> stringResource(R.string.spacepro_artifacts_error_not_revoked)
                    SpatialArtifactsPolicy.ERROR_INVALID_ORIGIN -> stringResource(R.string.spacepro_artifacts_error_invalid_origin)
                    SpatialArtifactsPolicy.ERROR_SHARING_READ_ONLY -> stringResource(R.string.spacepro_artifacts_error_read_only)
                    SpatialArtifactsPolicy.ERROR_HUB_UNAVAILABLE -> stringResource(R.string.spacepro_artifacts_error_unavailable)
                    else -> stringResource(R.string.spacepro_artifacts_error_failed, state.errorDetail ?: "").trimEnd(':', '：', ' ')
                }
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                        .border(SpatialTokens.Hairline, palette.dangerAccent, RoundedCornerShape(SpatialTokens.ControlRadius))
                        .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Text(text = msg, style = spatialMetaStyle(), color = palette.dangerAccent, modifier = Modifier.weight(1f))
                    Button(onClick = onDismissError) {
                        Text(stringResource(R.string.spacepro_artifacts_dismiss))
                    }
                }
            }

            state.sharingSite?.let { site ->
                Text(
                    text = stringResource(
                        R.string.spacepro_artifacts_sharing_origin,
                        site.origin.ifBlank { site.defaultOrigin },
                    ),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
            if (!state.loaded) {
                Text(text = stringResource(R.string.spacepro_artifacts_unloaded), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else if (!state.supported) {
                Text(text = stringResource(R.string.spacepro_artifacts_unsupported), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else if (state.artifacts.isEmpty()) {
                Text(text = stringResource(R.string.spacepro_artifacts_empty), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else {
                state.artifacts.forEach { artifact ->
                    key(artifact.artifactId) {
                        ArtifactRow(
                            artifact = artifact,
                            isBusy = SpatialArtifactsPolicy.busyArtifact(artifact.artifactId) in state.busyKeys,
                            isConfirmingDelete = confirmDeleteId == artifact.artifactId,
                            onRevoke = { onRevokeArtifact(artifact.artifactId) },
                            onRepublish = { onRepublishArtifact(artifact.artifactId) },
                            onRequestDelete = { confirmDeleteId = artifact.artifactId },
                            onCancelDelete = { confirmDeleteId = null },
                            onConfirmDelete = {
                                onDeleteArtifact(artifact.artifactId)
                                confirmDeleteId = null
                            },
                        )
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ArtifactRow(
    artifact: Artifact,
    isBusy: Boolean,
    isConfirmingDelete: Boolean,
    onRevoke: () -> Unit,
    onRepublish: () -> Unit,
    onRequestDelete: () -> Unit,
    onCancelDelete: () -> Unit,
    onConfirmDelete: () -> Unit,
) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Text(
            text = artifact.title.ifBlank { artifact.artifactId },
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (isConfirmingDelete) {
            Text(
                text = stringResource(R.string.spacepro_artifacts_delete_confirm, artifact.title.ifBlank { artifact.artifactId }),
                style = spatialMetaStyle(),
                color = palette.dangerAccent,
            )
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.DestructiveGap),
            ) {
                Button(
                    enabled = !isBusy,
                    colors = ButtonDefaults.buttonColors(
                        containerColor = palette.dangerAccent,
                        contentColor = palette.onDangerAccent,
                    ),
                    onClick = onConfirmDelete,
                ) {
                    Text(stringResource(R.string.spacepro_artifacts_delete))
                }
                Button(onClick = onCancelDelete) {
                    Text(stringResource(R.string.spacepro_artifacts_cancel))
                }
            }
        } else {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (SpatialArtifactsPolicy.canRevoke(artifact)) {
                    Button(enabled = !isBusy, onClick = onRevoke) {
                        Text(stringResource(R.string.spacepro_artifacts_revoke))
                    }
                }
                if (SpatialArtifactsPolicy.canRepublish(artifact)) {
                    Button(enabled = !isBusy, onClick = onRepublish) {
                        Text(stringResource(R.string.spacepro_artifacts_republish))
                    }
                }
                if (SpatialArtifactsPolicy.canDelete(artifact)) {
                    Button(enabled = !isBusy, onClick = onRequestDelete) {
                        Text(stringResource(R.string.spacepro_artifacts_delete))
                    }
                }
            }
        }
    }
}
