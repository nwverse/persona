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
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.Text
import persona.core.contracts.api.ReplyTranslationMode
import persona.core.contracts.api.TranslationPrefs
import persona.spacepro.R
import persona.spacepro.state.SpatialTranslationPhase
import persona.spacepro.state.SpatialTranslationPolicy
import persona.spacepro.state.SpatialTranslationState

/**
 * Default-collapsed standalone Cloud Crystal inline message translation section.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialTranslationSection(
    state: SpatialTranslationState,
    onSelectTargetLanguage: (String) -> Unit,
    onSelectDisplayMode: (ReplyTranslationMode) -> Unit,
    onDismissMessage: (String) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    val toggleLabel = stringResource(
        if (expanded) R.string.spacepro_translation_collapse else R.string.spacepro_translation_expand,
    )
    val modeLabel = stringResource(
        if (state.displayMode == ReplyTranslationMode.Bilingual) {
            R.string.spacepro_translation_mode_bilingual
        } else {
            R.string.spacepro_translation_mode_only
        },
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
                .semantics { stateDescription = toggleLabel }
                .clickable(role = Role.Button, onClickLabel = toggleLabel) { expanded = !expanded },
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = stringResource(R.string.spacepro_translation_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(
                        R.string.spacepro_translation_summary,
                        TranslationPrefs.languageName(state.targetLanguage),
                        modeLabel,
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
                    SpatialTranslationPolicy.ERROR_HUB_UNAVAILABLE -> stringResource(R.string.spacepro_translation_error_unavailable)
                    SpatialTranslationPolicy.ERROR_UNSUPPORTED -> stringResource(R.string.spacepro_translation_unsupported)
                    SpatialTranslationPolicy.ERROR_EMPTY_SOURCE -> stringResource(R.string.spacepro_translation_error_empty_source)
                    SpatialTranslationPolicy.ERROR_EMPTY_RESULT -> stringResource(R.string.spacepro_translation_error_empty_result)
                    else -> stringResource(R.string.spacepro_translation_error_failed, state.errorDetail ?: "").trimEnd(':', '：', ' ')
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
                        Text(stringResource(R.string.spacepro_translation_dismiss))
                    }
                }
            }

            if (!state.supported) {
                Text(
                    text = stringResource(R.string.spacepro_translation_unsupported),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else {
                Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    Text(
                        text = stringResource(R.string.spacepro_translation_mode_label),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        listOf(
                            ReplyTranslationMode.Bilingual to R.string.spacepro_translation_mode_bilingual,
                            ReplyTranslationMode.Translation to R.string.spacepro_translation_mode_only,
                        ).forEach { (mode, labelRes) ->
                            val isSelected = state.displayMode == mode
                            Button(
                                modifier = Modifier.semantics { selected = isSelected },
                                onClick = { onSelectDisplayMode(mode) },
                            ) {
                                Text(
                                    if (isSelected) {
                                        stringResource(R.string.spacepro_translation_selected_badge, stringResource(labelRes))
                                    } else {
                                        stringResource(labelRes)
                                    },
                                )
                            }
                        }
                    }
                }

                Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                    Text(
                        text = stringResource(R.string.spacepro_translation_target_label),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    ) {
                        TranslationPrefs.languages.forEach { lang ->
                            val isSelected = state.targetLanguage == lang.code
                            Button(
                                modifier = Modifier.semantics { selected = isSelected },
                                onClick = { onSelectTargetLanguage(lang.code) },
                            ) {
                                Text(
                                    if (isSelected) {
                                        stringResource(R.string.spacepro_translation_selected_badge, lang.name)
                                    } else {
                                        lang.name
                                    },
                                )
                            }
                        }
                    }
                }

                state.activeEntry?.let { entry ->
                    Column(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
                            .background(palette.selectedSurface)
                            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
                            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
                        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
                    ) {
                        val phaseLabel = when (entry.phase) {
                            SpatialTranslationPhase.Translating -> stringResource(R.string.spacepro_translation_status_streaming)
                            SpatialTranslationPhase.Ready -> stringResource(R.string.spacepro_translation_status_ready)
                            SpatialTranslationPhase.Error -> stringResource(R.string.spacepro_translation_status_failed)
                            SpatialTranslationPhase.Idle -> stringResource(R.string.spacepro_translation_status_idle)
                        }
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            verticalAlignment = Alignment.CenterVertically,
                            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                        ) {
                            Text(
                                text = phaseLabel,
                                style = spatialMetaStyle(),
                                color = palette.secondaryInk,
                                modifier = Modifier.weight(1f),
                            )
                            Button(onClick = { onDismissMessage(entry.messageId) }) {
                                Text(
                                    stringResource(
                                        if (entry.phase == SpatialTranslationPhase.Translating) {
                                            R.string.spacepro_translation_cancel
                                        } else {
                                            R.string.spacepro_translation_clear
                                        },
                                    ),
                                )
                            }
                        }
                        val displayedText = entry.renderForMode(state.displayMode)
                        if (displayedText.isNotBlank()) {
                            Text(
                                text = displayedText,
                                style = spatialSubtitleStyle(),
                                color = palette.primaryInk,
                            )
                        }
                    }
                }
            }
        }
    }
}
