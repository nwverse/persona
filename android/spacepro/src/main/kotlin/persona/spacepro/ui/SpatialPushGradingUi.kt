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
import persona.core.contracts.api.AttentionMode
import persona.spacepro.R
import persona.spacepro.state.SpatialPushGradingPolicy
import persona.spacepro.state.SpatialPushGradingState

/**
 * Default-collapsed standalone Cloud Crystal section for Hub push grading, held-push history,
 * attention mode, urgent call computer ringing, and task-workspace digest window.
 *
 * Intentionally unmounted on governed `SettingsPane.kt` until a slot is registered in
 * `spec/ui-governance/slots.json`.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialPushGradingSection(
    state: SpatialPushGradingState,
    onRefresh: () -> Unit,
    onTogglePushGrading: (Boolean) -> Unit,
    onSelectAttentionMode: (String) -> Unit,
    onToggleUrgentCallRing: (Boolean) -> Unit,
    onSelectDigestWindow: (Int) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    val stateDesc = stringResource(
        if (expanded) R.string.spacepro_push_grading_collapse
        else R.string.spacepro_push_grading_expand,
    )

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
                .semantics { stateDescription = stateDesc }
                .clickable(role = Role.Button, onClickLabel = stateDesc) { expanded = !expanded },
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = stringResource(R.string.spacepro_push_grading_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_push_grading_held_count, state.totalHeldPushes),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                    maxLines = 1,
                )
            }
            Text(
                text = stateDesc,
                style = spatialMetaStyle(),
                color = palette.primaryInk,
                maxLines = 1,
            )
        }

        if (expanded) {
            Button(enabled = !state.loading, onClick = onRefresh) {
                Text(stringResource(R.string.spacepro_push_grading_refresh))
            }

            state.errorKey?.let { key ->
                val message = when (key) {
                    SpatialPushGradingPolicy.ERROR_HUB_UNAVAILABLE ->
                        stringResource(R.string.spacepro_push_grading_error_unavailable)
                    SpatialPushGradingPolicy.ERROR_DIGEST_UNAVAILABLE ->
                        stringResource(R.string.spacepro_push_grading_error_digest_unavailable)
                    SpatialPushGradingPolicy.ERROR_INVALID_MINUTES ->
                        stringResource(R.string.spacepro_push_grading_error_invalid_minutes)
                    SpatialPushGradingPolicy.ERROR_ATTENTION_UNAVAILABLE ->
                        stringResource(R.string.spacepro_push_grading_error_attention_unavailable)
                    SpatialPushGradingPolicy.ERROR_ATTENTION_READ_ONLY ->
                        stringResource(R.string.spacepro_push_grading_error_read_only)
                    SpatialPushGradingPolicy.ERROR_URGENT_UNAVAILABLE ->
                        stringResource(R.string.spacepro_push_grading_error_urgent_unavailable)
                    else -> stringResource(
                        R.string.spacepro_push_grading_error_failed,
                        state.errorDetail ?: "",
                    ).trimEnd(':', '：', ' ')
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
                    Text(
                        text = message,
                        style = spatialMetaStyle(),
                        color = palette.dangerAccent,
                        modifier = Modifier.weight(1f),
                    )
                    Button(onClick = onDismissError) {
                        Text(stringResource(R.string.spacepro_push_grading_dismiss))
                    }
                }
            }

            if (!state.loaded) {
                Text(
                    text = stringResource(
                        if (state.loading) R.string.spacepro_push_grading_loading
                        else R.string.spacepro_push_grading_unloaded,
                    ),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else {
            if (state.pushGradingSupported && state.pushGradingEnabled != null) {
                val enabled = state.pushGradingEnabled
                val pushLabel = stringResource(
                    if (enabled) R.string.spacepro_push_grading_enabled
                    else R.string.spacepro_push_grading_disabled,
                )
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Text(
                        text = pushLabel,
                        style = spatialBodyStyle(),
                        color = palette.primaryInk,
                        modifier = Modifier.weight(1f),
                    )
                    Button(
                        enabled = SpatialPushGradingPolicy.BUSY_PUSH_GRADING !in state.busyKeys,
                        onClick = { onTogglePushGrading(!enabled) },
                    ) {
                        Text(
                            stringResource(
                                if (enabled) R.string.spacepro_push_grading_turn_off
                                else R.string.spacepro_push_grading_turn_on,
                            ),
                        )
                    }
                }
            }

            if (state.attentionSupported && state.attentionStatus != null) {
                val availableModes = state.attentionStatus.modes
                    .filter { it in SpatialPushGradingPolicy.VALID_MODES }
                    .ifEmpty { AttentionMode.ORDERED }
                Text(
                    text = stringResource(R.string.spacepro_push_grading_attention_label),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    availableModes.forEach { mode ->
                        val active = state.activeAttentionMode == mode
                        Button(
                            enabled = state.canWriteAttention &&
                                SpatialPushGradingPolicy.BUSY_ATTENTION !in state.busyKeys &&
                                !active,
                            onClick = { onSelectAttentionMode(mode) },
                        ) {
                            Text(
                                stringResource(
                                    when (mode) {
                                        AttentionMode.FRAGMENT -> R.string.spacepro_push_grading_mode_fragment
                                        AttentionMode.IMMERSIVE -> R.string.spacepro_push_grading_mode_immersive
                                        AttentionMode.QUIET -> R.string.spacepro_push_grading_mode_quiet
                                        else -> R.string.spacepro_push_grading_mode_normal
                                    },
                                ),
                            )
                        }
                    }
                }
            }

            if (state.urgentCallSupported && state.urgentCallStatus != null) {
                val ringing = state.urgentCallStatus.ringComputers
                Row(
                    modifier = Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    Text(
                        text = stringResource(
                            if (ringing) R.string.spacepro_push_grading_urgent_on
                            else R.string.spacepro_push_grading_urgent_off,
                        ),
                        style = spatialBodyStyle(),
                        color = palette.primaryInk,
                        modifier = Modifier.weight(1f),
                    )
                    Button(
                        enabled = state.urgentCallStatus.canWrite &&
                            SpatialPushGradingPolicy.BUSY_URGENT_CALL !in state.busyKeys,
                        onClick = { onToggleUrgentCallRing(!ringing) },
                    ) {
                        Text(
                            stringResource(
                                if (ringing) R.string.spacepro_push_grading_turn_off
                                else R.string.spacepro_push_grading_turn_on,
                            ),
                        )
                    }
                }
            }

            if (state.workspacePrefsSupported) {
                Text(
                    text = stringResource(R.string.spacepro_push_grading_digest_label),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                ) {
                    SpatialPushGradingPolicy.VALID_DIGEST_OPTIONS.forEach { minutes ->
                        val selected = state.digestWindowMinutes == minutes
                        Button(
                            enabled = SpatialPushGradingPolicy.BUSY_DIGEST_WINDOW !in state.busyKeys && !selected,
                            onClick = { onSelectDigestWindow(minutes) },
                        ) {
                            Text(
                                if (minutes == 0) stringResource(R.string.spacepro_push_grading_digest_off)
                                else stringResource(R.string.spacepro_push_grading_digest_minutes, minutes),
                            )
                        }
                    }
                }
            }

            if (state.heldPushesSupported) {
                Text(
                    text = stringResource(R.string.spacepro_push_grading_held_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                )
                if (state.heldPushes.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_push_grading_held_empty),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                } else {
                    state.heldPushes.forEachIndexed { idx, item ->
                        key("${item.at}|${item.level}|$idx") {
                            Column(
                                modifier = Modifier
                                    .fillMaxWidth()
                                    .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .background(palette.cardSurface)
                                    .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                                    .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
                                verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap),
                            ) {
                                Row(
                                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                                    verticalAlignment = Alignment.CenterVertically,
                                ) {
                                    Box(
                                        modifier = Modifier
                                            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
                                            .background(palette.selectedSurface)
                                            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.MicroGap),
                                    ) {
                                        Text(
                                            text = item.level,
                                            style = spatialMetaStyle(),
                                            color = palette.primaryInk,
                                        )
                                    }
                                    Text(
                                        text = item.title?.takeIf { it.isNotBlank() }
                                            ?: item.summary?.takeIf { it.isNotBlank() }
                                            ?: item.reason,
                                        style = spatialBodyStyle(),
                                        color = palette.primaryInk,
                                        maxLines = 1,
                                        overflow = TextOverflow.Ellipsis,
                                        modifier = Modifier.weight(1f),
                                    )
                                }
                                Text(
                                    text = "${item.reason} · ${item.at}",
                                    style = spatialMetaStyle(),
                                    color = palette.secondaryInk,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                    }
                }
            }
            }
        }
    }
}
