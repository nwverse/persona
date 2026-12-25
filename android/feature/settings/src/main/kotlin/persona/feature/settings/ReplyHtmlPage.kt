package persona.feature.settings

import android.annotation.SuppressLint
import android.webkit.WebView
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.webkit.WebViewCompat
import kotlinx.coroutines.delay
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.rowPadding

/** How often a page that waits for one of the [AssistantHtmlSandbox.MostRunning] places asks again. */
private const val PlaceRetryMillis = 1_000L

/**
 * An HTML page a reply shows (`ViewBlocks.page`; docs/protocol/protocol.md "Pages in a reply"), in the sandbox of an
 * assistant's HTML card ([AssistantHtmlSandbox]) while it is on screen. Nothing in it answers: of all it may ask for,
 * only the height it reports is taken.
 */
@Composable
internal fun ReplyHtmlPage(title: String, html: String, fullScreen: Boolean, onClose: () -> Unit) {
    if (!AssistantHtmlSandbox.runnable()) {
        PageNote(stringResource(R.string.settings_page_cannot_run))
        return
    }
    RunningPage(html, fills = false, paused = fullScreen)
    if (fullScreen) HtmlFullScreenModal(title, onClose) { RunningPage(html, fills = true, paused = false) }
}

@SuppressLint("ClickableViewAccessibility")
@Composable
private fun RunningPage(html: String, fills: Boolean, paused: Boolean) {
    val palette = PersonaTheme.palette
    val shapes = PersonaTheme.shapes
    // Its script may have drawn with the old colors: the page starts again when the theme changes.
    val theme = remember(palette, shapes) { HtmlThemeTokens.from(palette, shapes) }
    var run by remember(html) { mutableIntStateOf(0) }
    var stopped by remember(html, run) { mutableStateOf(false) }
    // Kept with the row, so a page scrolled back to has its height before it has drawn again.
    var height by rememberSaveable(html) { mutableIntStateOf(FirstHeightDp) }
    val runs = rememberRunningPlace(wanted = !stopped && !paused)
    when {
        runs -> key(html, run, theme) {
            AndroidView(
                factory = { context ->
                    WebView(context).also { view ->
                        AssistantHtmlSandbox.configure(view, blocked = {}, gone = { stopped = true })
                        val policy = HtmlBridgePolicy()
                        WebViewCompat.addWebMessageListener(view, AssistantHtmlSandbox.BridgeObject, setOf("*")) { _, message, _, isMainFrame, _ ->
                            if (!fills) policy.readResize(message.data, isMainFrame, instance = 0, current = 0)?.let { height = it }
                        }
                        AssistantHtmlSandbox.load(view, html, bridge = true, theme = theme)
                    }
                },
                modifier = if (fills) Modifier.fillMaxSize() else Modifier.fillMaxWidth().height(height.dp),
                onRelease = { view ->
                    val _ = runCatching { WebViewCompat.removeWebMessageListener(view, AssistantHtmlSandbox.BridgeObject) }
                    view.stopLoading()
                    view.loadUrl("about:blank")
                    view.destroy()
                },
            )
        }
        stopped -> PageNote(stringResource(R.string.settings_card_html_stopped)) { run++ }
        !paused -> PageNote(stringResource(R.string.settings_card_html_too_many))
    }
}

/** One of the [AssistantHtmlSandbox.MostRunning] places while [wanted]: held once one is free, given back when it no longer is. */
@Composable
private fun rememberRunningPlace(wanted: Boolean): Boolean {
    var held by remember { mutableStateOf(false) }
    LaunchedEffect(wanted) {
        while (wanted && !held) {
            if (AssistantHtmlSandbox.claim()) held = true else delay(PlaceRetryMillis)
        }
    }
    DisposableEffect(wanted) {
        onDispose { if (held) { AssistantHtmlSandbox.release(); held = false } }
    }
    return held && wanted
}

@Composable
private fun PageNote(text: String, onRetry: (() -> Unit)? = null) {
    Column(
        Modifier.fillMaxWidth().padding(horizontal = rowPadding, vertical = Tokens.Space.m),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Text(text, style = PersonaTheme.type.caption, color = PersonaTheme.palette.ink2)
        if (onRetry != null) {
            JButton(stringResource(R.string.settings_card_html_retry), onRetry, kind = JButtonKind.Quiet, size = JButtonSize.Small, icon = PersonaIcons.retry)
        }
    }
}

/** The height of a page that has not said how tall it is. */
private const val FirstHeightDp = 160
