package persona.android.assist

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.android.R
import persona.core.designsystem.ChatHint
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon

/**
 * Single-line special event strip inside the Digital Assistant floating overlay for extension callbacks and other
 * Persona-injected events: never rendered as a user bubble or raw model-facing prompt.
 */
@Composable
internal fun AssistOverlayEventStrip(turn: AssistOverlayTurn) {
    var expanded by rememberSaveable(turn.id) { mutableStateOf(false) }
    val palette = PersonaTheme.palette
    val (icon, tint) = overlayEventIcon(turn.eventKind, turn.eventState)
    val hasDetail = !turn.eventDetail.isNullOrBlank()
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("assist-event-strip-${turn.id}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
    ) {
        ChatHint(
            text = turn.text,
            icon = icon,
            tint = tint,
            onClick = if (hasDetail) {
                { expanded = !expanded }
            } else {
                null
            },
            onClickLabel = stringResource(R.string.app_assist_event_view_details),
        )
        if (expanded && hasDetail) {
            Text(
                text = turn.eventDetail.orEmpty(),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
                modifier = Modifier
                    .fillMaxWidth()
                    .clip(PersonaTheme.shapes.cardShape)
                    .background(palette.surfaceStrong)
                    .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
                    .testTag("assist-event-detail-${turn.id}"),
            )
        }
    }
}

@Composable
private fun overlayEventIcon(kind: String?, state: String?): Pair<PhIcon, Color> {
    val palette = PersonaTheme.palette
    return when (kind) {
        "extension_event" -> when (state) {
            "critical" -> PersonaIcons.errorFilled to palette.danger.dot
            "warning" -> PersonaIcons.error to palette.needsYou.text
            else -> PersonaIcons.plugins to palette.ink3
        }
        else -> PersonaIcons.info to palette.ink3
    }
}
