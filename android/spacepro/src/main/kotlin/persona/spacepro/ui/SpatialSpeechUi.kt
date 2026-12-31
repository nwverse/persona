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
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.semantics.toggleableState
import androidx.compose.ui.state.ToggleableState
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.Text
import persona.spacepro.R
import persona.spacepro.state.SpatialSpeechPolicy
import persona.spacepro.state.SpatialSpeechState
import persona.spacepro.state.SpatialSpeechStatus
import kotlin.math.abs

/**
 * Default-collapsed standalone Cloud Crystal spoken-reply TTS control card with dictation
 * AudioFocus interlock indicators and speech-rate presets.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialSpeechSection(
    state: SpatialSpeechState,
    onToggleAutoSpeak: (Boolean) -> Unit,
    onSelectRate: (Float) -> Unit,
    onStop: () -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    val toggleLabel = stringResource(
        if (expanded) R.string.spacepro_speech_collapse else R.string.spacepro_speech_expand,
    )
    val statusText = when {
        state.dictationActive -> stringResource(R.string.spacepro_speech_status_dictation_paused)
        state.status == SpatialSpeechStatus.Speaking || state.status == SpatialSpeechStatus.Preparing ->
            stringResource(R.string.spacepro_speech_status_speaking)
        state.status == SpatialSpeechStatus.Unavailable ->
            stringResource(R.string.spacepro_speech_status_unavailable)
        else -> stringResource(R.string.spacepro_speech_status_ready)
    }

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
                .semantics { stateDescription = toggleLabel }
                .clickable(role = Role.Button, onClickLabel = toggleLabel) { expanded = !expanded },
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = stringResource(R.string.spacepro_speech_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(
                        R.string.spacepro_speech_summary,
                        statusText,
                        SpatialSpeechPolicy.formatRateBadge(state.speechRate),
                    ),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            Text(text = toggleLabel, style = spatialMetaStyle(), color = palette.primaryInk)
        }

        if (expanded) {
            state.errorKey?.let { key ->
                val msg = when (key) {
                    SpatialSpeechPolicy.ERROR_UNAVAILABLE -> stringResource(R.string.spacepro_speech_error_unavailable)
                    SpatialSpeechPolicy.ERROR_EMPTY_CONTENT -> stringResource(R.string.spacepro_speech_error_empty)
                    SpatialSpeechPolicy.ERROR_DICTATION_ACTIVE -> stringResource(R.string.spacepro_speech_error_dictation)
                    else -> stringResource(R.string.spacepro_speech_error_failed, state.errorDetail ?: "").trimEnd(':', '：', ' ')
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
                        Text(stringResource(R.string.spacepro_speech_dismiss))
                    }
                }
            }

            if (state.dictationActive) {
                Text(
                    text = stringResource(R.string.spacepro_speech_dictation_notice),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }

            val controlsEnabled = state.status != SpatialSpeechStatus.Unavailable

            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(
                    modifier = if (controlsEnabled) {
                        Modifier.semantics { toggleableState = ToggleableState(state.autoSpeakReplies) }
                    } else {
                        Modifier
                    },
                    enabled = controlsEnabled,
                    onClick = { onToggleAutoSpeak(!state.autoSpeakReplies) },
                ) {
                    Text(
                        stringResource(
                            if (state.autoSpeakReplies) {
                                R.string.spacepro_speech_auto_on
                            } else {
                                R.string.spacepro_speech_auto_off
                            },
                        ),
                    )
                }
                if (state.isSpeaking) {
                    Button(onClick = onStop) {
                        Text(stringResource(R.string.spacepro_speech_stop))
                    }
                }
            }

            Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                Text(
                    text = stringResource(R.string.spacepro_speech_rate_label),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    SpatialSpeechPolicy.SPEECH_RATE_PRESETS.forEach { preset ->
                        val isSelected = abs(state.speechRate - preset) < 0.01f
                        val badge = SpatialSpeechPolicy.formatRateBadge(preset)
                        Button(
                            modifier = if (controlsEnabled) {
                                Modifier.semantics { selected = isSelected }
                            } else {
                                Modifier
                            },
                            enabled = controlsEnabled,
                            onClick = { onSelectRate(preset) },
                        ) {
                            Text(
                                if (isSelected) {
                                    stringResource(R.string.spacepro_speech_rate_selected, badge)
                                } else {
                                    badge
                                },
                            )
                        }
                    }
                }
            }
        }
    }
}
