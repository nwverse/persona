package persona.feature.chat

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.CancellationException
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.contentOrNull
import persona.core.contracts.Item
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.hubCodedFailure
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JIcon
import persona.core.designsystem.JLoading
import persona.core.designsystem.LocalViewBlocks
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.icons.PhIcons
import persona.core.designsystem.row
import persona.core.designsystem.rowPadding

internal const val REPLY_PAGE_TAG = "reply-page"

/** How far the read of a reply's page is. */
private sealed interface PageRead {
    data object Loading : PageRead
    data class Ready(val html: String) : PageRead
    /** [remedy]: what the reader can do about it, in the hub's words; null when there is nothing to say but that it failed. */
    data class Failed(val remedy: String?) : PageRead
}

/**
 * An HTML page a reply shows (a `visualization` item, #41216; web `VisualizationCard`): its title, and the page itself as
 * tall as what it draws, read when the card comes on screen. A tap on the title shows it full screen. While it loads and
 * when it can't be read the card keeps its title, so the reply never ends in nothing.
 */
@Composable
internal fun ReplyPageCard(item: Item) {
    val load = LocalChatRowActions.current?.page
    val draw = LocalViewBlocks.current?.page
    val name = item.visualization?.name.orEmpty().ifEmpty { stringResource(R.string.chat_page_untitled) }
    // A page in a shared picture is its title: nothing runs there.
    if (LocalInPicture.current) return JGroupItem(GroupPosition.Single) { PageTitle(name) }

    var attempt by remember(item.id) { mutableIntStateOf(0) }
    val read by produceState<PageRead>(PageRead.Loading, item.id, attempt, load) {
        value = PageRead.Loading
        value = if (load == null) PageRead.Failed(null) else try {
            PageRead.Ready(load(item))
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (error: Exception) {
            PageRead.Failed(pageRemedy(error))
        }
    }
    var fullScreen by rememberSaveable(item.id) { mutableStateOf(false) }
    JGroupItem(GroupPosition.Single, Modifier.testTag(REPLY_PAGE_TAG)) {
        val shown = read
        PageTitle(name, onOpen = if (shown is PageRead.Ready && draw != null) ({ fullScreen = true }) else null)
        when {
            shown is PageRead.Loading -> JLoading(text = stringResource(R.string.chat_page_loading))
            shown is PageRead.Ready && draw != null -> draw(name, shown.html, fullScreen) { fullScreen = false }
            else -> Column(
                Modifier.padding(start = rowPadding, end = rowPadding, bottom = Tokens.Space.m),
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Text((shown as? PageRead.Failed)?.remedy ?: stringResource(R.string.chat_page_failed),
                    style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
                JButton(stringResource(R.string.chat_page_retry), { attempt++ }, kind = JButtonKind.Secondary,
                    size = JButtonSize.Small, icon = PersonaIcons.retry)
            }
        }
    }
}

@Composable
private fun PageTitle(name: String, onOpen: (() -> Unit)? = null) {
    val palette = PersonaTheme.palette
    val open = stringResource(R.string.chat_page_full_screen)
    Row(
        Modifier.fillMaxWidth()
            .then(if (onOpen != null) Modifier.clickable(onClickLabel = open, role = Role.Button, onClick = onOpen) else Modifier)
            .heightIn(min = 44.dp.row)
            .padding(horizontal = rowPadding),
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        JIcon(PhIcons.ChartBar, null, size = Tokens.Space.l, tint = palette.ink3)
        Text(name, Modifier.weight(1f), style = PersonaTheme.type.caption, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
        if (onOpen != null) JIcon(PersonaIcons.expandMessage, null, size = Tokens.Space.l, tint = palette.ink3)
    }
}

/**
 * What the reader can do about a page that can't be read, in the hub's words: Orca, which alone has an Orca chat's pages, is
 * not running there, or the computer can't be reached.
 */
internal fun pageRemedy(error: Throwable): String? {
    val failure = hubCodedFailure(error) ?: return null
    val body = failure.rawBody?.let { runCatching { JsonCodec.parseToJsonElement(it) as? JsonObject }.getOrNull() } ?: return null
    fun words(field: String) = (body[field] as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull?.takeIf { it.isNotBlank() }
    return words("error").takeIf { words("reason") == "orca_away_page" || failure.code == "node_unreachable" }
}

/** The pages [reply] shows, each named on a line of its own, for a copy or an export of its words. */
internal fun pageNames(reply: Item, items: List<Item>, format: (String) -> String): String =
    items.filter { it.kind == "visualization" && it.role == reply.role && it.seq == reply.seq }
        .mapNotNull { it.visualization?.name?.takeIf(String::isNotEmpty) }.joinToString("\n") { format(it) }
