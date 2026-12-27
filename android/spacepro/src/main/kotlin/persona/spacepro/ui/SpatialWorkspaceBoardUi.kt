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
import androidx.compose.runtime.key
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
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Text
import persona.core.contracts.WorkspaceBoardCard
import persona.spacepro.R
import persona.spacepro.state.SpatialWorkspaceBoardPolicy
import persona.spacepro.state.SpatialWorkspaceBoardState

/**
 * Default-collapsed standalone Cloud Crystal Workspace Kanban Board view.
 * No nested `.verticalScroll` so it embeds safely inside scrolling panes.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun SpatialWorkspaceBoardSection(
    state: SpatialWorkspaceBoardState,
    onRefresh: () -> Unit,
    onSelectColumn: (String) -> Unit,
    onMoveCard: (String, String) -> Unit,
    onTogglePin: (String, Boolean) -> Unit,
    onToggleArchive: (String, Boolean) -> Unit,
    onToggleShowArchived: (Boolean) -> Unit,
    onDismissError: () -> Unit,
    modifier: Modifier = Modifier,
    initiallyExpanded: Boolean = false,
) {
    val palette = LocalSpatialPalette.current
    var expanded by remember { mutableStateOf(initiallyExpanded) }
    val stateDesc = stringResource(
        if (expanded) R.string.spacepro_board_collapse else R.string.spacepro_board_expand,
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
                    text = stringResource(R.string.spacepro_board_title),
                    style = spatialSubtitleStyle(),
                    color = palette.primaryInk,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                Text(
                    text = stringResource(
                        R.string.spacepro_board_summary,
                        state.columns.size,
                        state.board?.cards?.size ?: 0,
                    ),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            }
            Text(text = stateDesc, style = spatialMetaStyle(), color = palette.primaryInk)
        }

        if (expanded) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                Button(enabled = !state.loading, onClick = onRefresh) {
                    Text(stringResource(R.string.spacepro_board_refresh))
                }
                Button(onClick = { onToggleShowArchived(!state.showArchived) }) {
                    Text(
                        stringResource(
                            if (state.showArchived) R.string.spacepro_board_hide_archived
                            else R.string.spacepro_board_show_archived,
                        ),
                    )
                }
            }

            state.errorKey?.let { key ->
                val message = when (key) {
                    SpatialWorkspaceBoardPolicy.ERROR_CONFLICT -> stringResource(R.string.spacepro_board_error_conflict)
                    SpatialWorkspaceBoardPolicy.ERROR_READ_ONLY -> stringResource(R.string.spacepro_board_error_read_only)
                    SpatialWorkspaceBoardPolicy.ERROR_UNSUPPORTED -> stringResource(R.string.spacepro_board_unsupported)
                    SpatialWorkspaceBoardPolicy.ERROR_HUB_UNAVAILABLE -> stringResource(R.string.spacepro_board_error_unavailable)
                    else -> stringResource(R.string.spacepro_board_error_failed, state.errorDetail ?: "").trimEnd(':', '：', ' ')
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
                    Text(text = message, style = spatialMetaStyle(), color = palette.dangerAccent, modifier = Modifier.weight(1f))
                    Button(onClick = onDismissError) {
                        Text(stringResource(R.string.spacepro_board_dismiss))
                    }
                }
            }

            if (!state.loaded) {
                Text(
                    text = stringResource(R.string.spacepro_board_unloaded),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else if (!state.supported) {
                Text(
                    text = stringResource(R.string.spacepro_board_unsupported),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else if (!state.isBoardEnabled) {
                Text(
                    text = stringResource(R.string.spacepro_board_disabled),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else if (state.columns.isEmpty()) {
                Text(
                    text = stringResource(R.string.spacepro_board_empty),
                    style = spatialMetaStyle(),
                    color = palette.secondaryInk,
                )
            } else {
                val activeColumnId = state.selectedColumnId ?: state.columns.first().id
                FlowRow(
                    horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                    verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                ) {
                    state.columns.forEach { col ->
                        val active = col.id == activeColumnId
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
                            onClick = { onSelectColumn(col.id) },
                        ) {
                            Text(col.title)
                        }
                    }
                }

                val colCards = SpatialWorkspaceBoardPolicy.cardsForColumn(
                    cards = state.board?.cards.orEmpty(),
                    columnId = activeColumnId,
                    showArchived = state.showArchived,
                )
                if (colCards.isEmpty()) {
                    Text(
                        text = stringResource(R.string.spacepro_board_column_empty),
                        style = spatialMetaStyle(),
                        color = palette.secondaryInk,
                    )
                } else {
                    val busy = SpatialWorkspaceBoardPolicy.BUSY_BOARD in state.busyKeys
                    val colIndex = state.columns.indexOfFirst { it.id == activeColumnId }
                    val nextCol = state.columns.getOrNull(colIndex + 1)
                    colCards.forEach { card ->
                        key(card.id) {
                            BoardCardRow(
                                card = card,
                                canWrite = state.canWrite && !busy,
                                nextColumnTitle = nextCol?.title,
                                onMoveNext = { nextCol?.let { onMoveCard(card.id, it.id) } },
                                onTogglePin = { onTogglePin(card.id, !card.pinned) },
                                onToggleArchive = { onToggleArchive(card.id, !card.archived) },
                            )
                        }
                    }
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun BoardCardRow(
    card: WorkspaceBoardCard,
    canWrite: Boolean,
    nextColumnTitle: String?,
    onMoveNext: () -> Unit,
    onTogglePin: () -> Unit,
    onToggleArchive: () -> Unit,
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
            text = card.title,
            style = spatialSubtitleStyle(),
            color = palette.primaryInk,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        Text(
            text = card.branch?.takeIf { it.isNotBlank() }?.let { "${card.cwd} · $it" } ?: card.cwd,
            style = spatialMetaStyle(),
            color = palette.secondaryInk,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (canWrite) {
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
                verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
            ) {
                if (nextColumnTitle != null) {
                    Button(onClick = onMoveNext) {
                        Text(stringResource(R.string.spacepro_board_move_to, nextColumnTitle))
                    }
                }
                Button(onClick = onTogglePin) {
                    Text(
                        stringResource(
                            if (card.pinned) R.string.spacepro_board_unpin
                            else R.string.spacepro_board_pin,
                        ),
                    )
                }
                Button(onClick = onToggleArchive) {
                    Text(
                        stringResource(
                            if (card.archived) R.string.spacepro_board_restore
                            else R.string.spacepro_board_archive,
                        ),
                    )
                }
            }
        }
    }
}
