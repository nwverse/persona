package persona.feature.chat

import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import persona.core.contracts.Injected
import persona.core.designsystem.ChatHint
import persona.core.designsystem.JSheet
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.ReadingContent
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcon

/**
 * Single-line special event strip for extension callbacks (`Injected.kind == "extension_event"`): shows the concise
 * extension summary on one line instead of a user bubble or the raw anti-injection prompt, with optional sheet details.
 */
@Composable
internal fun ExtensionEventStrip(id: String, injected: Injected, showDetail: Boolean = true) {
    var open by rememberSaveable(id) { mutableStateOf(false) }
    val (icon, tint) = extensionEventIcon(injected.state)
    val label = injected.line.takeIf(String::isNotBlank) ?: stringResource(R.string.chat_extension_event_fallback)
    val onClick: (() -> Unit)? = if (showDetail && !injected.detail.isNullOrBlank()) {
        { open = true }
    } else {
        null
    }
    ChatHint(
        text = label,
        icon = icon,
        tint = tint,
        onClick = onClick,
        modifier = Modifier.testTag("extension-event-strip"),
        onClickLabel = stringResource(R.string.chat_extension_event_view_details),
    )
    if (open) {
        JSheet(onDismiss = { open = false }, title = injected.title ?: label, scrollable = true) {
            ReadingContent { ChatMarkdown(injected.detail.orEmpty(), "extension-event/$id") }
        }
    }
}

@Composable
private fun extensionEventIcon(state: String?): Pair<PhIcon, Color> {
    val palette = PersonaTheme.palette
    return when (state) {
        "critical" -> PersonaIcons.errorFilled to palette.danger.dot
        "warning" -> PersonaIcons.error to palette.needsYou.text
        else -> PersonaIcons.plugins to palette.ink3
    }
}
