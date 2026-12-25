package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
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
import com.pico.spatial.ui.design.Text
import persona.core.contracts.SessionKey
import persona.spacepro.R
import persona.spacepro.state.SpatialAgentArchivesPolicy
import persona.spacepro.state.SpatialAgentArchivesState

/**
 * Default-collapsed standalone Cloud Crystal recoverable Agent Session Archives list.
 * No nested `.verticalScroll` so it mounts cleanly inside scrolling panes.
 */
@Composable
fun SpatialAgentArchivesSection(
    state: SpatialAgentArchivesState,
    onRefresh: () -> Unit,
    onRestoreSession: (SessionKey) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    val stateDesc = stringResource(
        if (expanded) R.string.spacepro_archives_collapse else R.string.spacepro_archives_expand,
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
                    text = stringResource(R.string.spacepro_archives_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_archives_count, state.visibleSessions.size),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            Text(text = stateDesc, style = spatialMetaStyle(), color = palette.primaryInk)
        }

        if (expanded) {
            Button(enabled = !state.loading, onClick = onRefresh) {
                Text(stringResource(R.string.spacepro_archives_refresh))
            }

            state.errorKey?.let { key ->
                val msg = when (key) {
                    SpatialAgentArchivesPolicy.ERROR_HUB_UNAVAILABLE -> stringResource(R.string.spacepro_archives_error_unavailable)
                    SpatialAgentArchivesPolicy.ERROR_UNSUPPORTED -> stringResource(R.string.spacepro_archives_unsupported)
                    else -> stringResource(R.string.spacepro_archives_error_failed, state.errorDetail ?: "").trimEnd(':', '：', ' ')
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
                        Text(stringResource(R.string.spacepro_archives_dismiss))
                    }
                }
            }

            if (!state.loaded) {
                Text(text = stringResource(R.string.spacepro_archives_unloaded), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else if (!state.supported) {
                Text(text = stringResource(R.string.spacepro_archives_unsupported), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else if (state.visibleSessions.isEmpty()) {
                Text(text = stringResource(R.string.spacepro_archives_empty), style = spatialMetaStyle(), color = palette.secondaryInk)
            } else {
                state.visibleSessions.forEach { session ->
                    key(session.key) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                .background(palette.cardSurface)
                                .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                                Text(
                                    text = session.title.ifBlank { session.sessionId },
                                    style = spatialSubtitleStyle(),
                                    color = palette.primaryInk,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                                Text(
                                    text = session.machineId,
                                    style = spatialMetaStyle(),
                                    color = palette.secondaryInk,
                                    maxLines = 1,
                                )
                            }
                            Button(
                                enabled = session.key !in state.busySessionKeys,
                                onClick = { onRestoreSession(session.key) },
                            ) {
                                Text(stringResource(R.string.spacepro_archives_restore))
                            }
                        }
                    }
                }
            }
        }
    }
}
