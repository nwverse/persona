package persona.spacepro.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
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
import androidx.compose.ui.semantics.selected
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextOverflow
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import persona.spacepro.R
import persona.spacepro.state.ShortcutCatalogEntry
import persona.spacepro.state.ShortcutCategory
import persona.spacepro.state.SpatialShortcutCatalog

/**
 * Standalone Cloud Crystal keyboard-shortcut cheat-sheet overlay driven by [SpatialShortcutCatalog].
 * Uses strictly `SpatialTokens` (zero raw `.dp`), stable `key(...)` rows, and localized labels.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialShortcutCheatSheetOverlay(
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
    initialCategory: ShortcutCategory? = null,
) {
    val palette = LocalSpatialPalette.current
    var selectedCategory by remember(initialCategory) { mutableStateOf(initialCategory) }
    val rows = remember(selectedCategory) { SpatialShortcutCatalog.entriesFor(selectedCategory) }
    val scrollState = rememberScrollState()

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.CardRadius))
            .background(palette.readingInset)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.CardRadius))
            .verticalScroll(scrollState)
            .padding(horizontal = SpatialTokens.GapRelaxed, vertical = SpatialTokens.GapMin),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
        ) {
            Column(modifier = Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap)) {
                Text(
                    text = stringResource(R.string.spacepro_shortcuts_sheet_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(R.string.spacepro_shortcuts_sheet_hint),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            Button(onClick = onDismiss) {
                Text(stringResource(R.string.spacepro_shortcuts_sheet_close))
            }
        }

        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            val allSelected = selectedCategory == null
            Button(
                modifier = Modifier.semantics { selected = allSelected },
                colors = if (allSelected) {
                    ButtonDefaults.buttonColors(
                        containerColor = palette.selectedSurface,
                        contentColor = palette.primaryInk,
                    )
                } else {
                    ButtonDefaults.buttonColors()
                },
                onClick = { selectedCategory = null },
            ) {
                Text(stringResource(R.string.spacepro_shortcuts_cat_all))
            }
            ShortcutCategory.entries.forEach { category ->
                val active = selectedCategory == category
                Button(
                    modifier = Modifier.semantics { selected = active },
                    colors = if (active) {
                        ButtonDefaults.buttonColors(
                            containerColor = palette.selectedSurface,
                            contentColor = palette.primaryInk,
                        )
                    } else {
                        ButtonDefaults.buttonColors()
                    },
                    onClick = { selectedCategory = category },
                ) {
                    Text(stringResource(categoryLabelRes(category)))
                }
            }
        }

        rows.forEach { entry ->
            key(entry.id) {
                ShortcutCatalogRow(entry = entry)
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun ShortcutCatalogRow(entry: ShortcutCatalogEntry) {
    val palette = LocalSpatialPalette.current
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(SpatialTokens.ControlRadius))
            .background(palette.cardSurface)
            .border(SpatialTokens.Hairline, palette.subtleBorder, RoundedCornerShape(SpatialTokens.ControlRadius))
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.GapCozy),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap),
    ) {
        FlowRow(
            modifier = Modifier.fillMaxWidth(),
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.MicroGap),
        ) {
            Text(
                text = stringResource(entryLabelRes(entry.id)),
                style = spatialBodyStyle(),
                color = palette.primaryInk,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
            KeycapPill(entry.chord)
            entry.altChord?.let { KeycapPill(it) }
        }
    }
}

@Composable
private fun KeycapPill(chord: String) {
    val palette = LocalSpatialPalette.current
    Box(
        modifier = Modifier
            .clip(RoundedCornerShape(SpatialTokens.PillRadius))
            .background(palette.selectedSurface)
            .padding(horizontal = SpatialTokens.GapCozy, vertical = SpatialTokens.MicroGap),
    ) {
        Text(
            text = chord,
            style = spatialMetaStyle(),
            color = palette.primaryInk,
            maxLines = 1,
        )
    }
}

private fun categoryLabelRes(category: ShortcutCategory): Int = when (category) {
    ShortcutCategory.Navigation -> R.string.spacepro_shortcuts_cat_nav
    ShortcutCategory.VoiceAndOverlays -> R.string.spacepro_shortcuts_cat_voice
    ShortcutCategory.DetachedWindow -> R.string.spacepro_shortcuts_cat_detached
    ShortcutCategory.RemoteScreen -> R.string.spacepro_shortcuts_cat_remote
}

private fun entryLabelRes(id: String): Int = when (id) {
    "nav.quick_switcher" -> R.string.spacepro_shortcut_quick_switcher
    "nav.assistant" -> R.string.spacepro_shortcut_open_assistant
    "nav.agents" -> R.string.spacepro_shortcut_open_agents
    "nav.settings" -> R.string.spacepro_shortcut_open_settings
    "nav.sidebar" -> R.string.spacepro_shortcut_toggle_sidebar
    "nav.new_chat" -> R.string.spacepro_shortcut_new_chat
    "nav.prev_pane" -> R.string.spacepro_shortcut_prev_pane
    "nav.next_pane" -> R.string.spacepro_shortcut_next_pane
    "voice.dictation" -> R.string.spacepro_shortcut_dictation
    "voice.mute" -> R.string.spacepro_shortcut_mute_tts
    "overlay.cheat_sheet" -> R.string.spacepro_shortcut_cheat_sheet
    "overlay.dismiss" -> R.string.spacepro_shortcut_dismiss
    "detached.dictation" -> R.string.spacepro_shortcut_detached_dictation
    "detached.dismiss" -> R.string.spacepro_shortcut_dismiss
    "remote.zoom_in" -> R.string.spacepro_shortcut_zoom_in
    "remote.zoom_out" -> R.string.spacepro_shortcut_zoom_out
    "remote.zoom_reset" -> R.string.spacepro_shortcut_zoom_reset
    "remote.reload" -> R.string.spacepro_shortcut_reload
    "remote.dismiss" -> R.string.spacepro_shortcut_dismiss
    else -> R.string.spacepro_shortcuts_sheet_title
}
