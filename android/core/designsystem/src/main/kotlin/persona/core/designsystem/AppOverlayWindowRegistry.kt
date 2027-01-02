package persona.core.designsystem

import android.view.View
import android.view.Window
import androidx.compose.foundation.layout.Box
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.window.DialogWindowProvider

/**
 * Tracks active platform overlay windows (`JFullScreen` dialogs, `JSheet` / `JSettingsSheet` bottom
 * sheets, `JPageSizedSettingsSheet`, and `JDialog` alerts) so the app-root screenshot watermark host can:
 * 1) Capture the topmost visible application window (or composite translucent sheets over the
 *    activity window) instead of capturing only the obscured activity window behind a dialog.
 * 2) Render its Share / Save action overlay inside that topmost window so it stays visible and
 *    interactive above full-screen dialogs and sheets (#53595).
 */
@Stable
class AppOverlayWindowRegistry {
    /** One active platform dialog/sheet window entry. */
    @Stable
    class Entry internal constructor(
        val id: Any,
        val windowProvider: () -> Window?,
        val fullScreen: Boolean,
        val canHostOverlay: Boolean,
        val dark: Boolean,
    ) {
        internal var overlayContent by mutableStateOf<(@Composable () -> Unit)?>(null)
    }

    private val entries = mutableStateListOf<Entry>()

    /** The topmost active platform overlay window, or `null` when only the base Activity window is showing. */
    val topEntry: Entry? get() = entries.lastOrNull()

    /** Snapshot of all currently registered overlay windows from bottom to top. */
    val activeEntries: List<Entry> get() = entries.toList()

    internal fun attach(entry: Entry) {
        entries.removeAll { it.id == entry.id }
        entries.add(entry)
    }

    internal fun detach(entry: Entry) {
        entry.overlayContent = null
        entries.remove(entry)
    }

    /** Routes [content] to [target] (clearing any other entries). */
    fun setOverlayFor(target: Entry?, content: (@Composable () -> Unit)?) {
        entries.forEach { entry ->
            entry.overlayContent = if (entry === target && entry.canHostOverlay) content else null
        }
    }
}

val LocalAppOverlayWindowRegistry = staticCompositionLocalOf<AppOverlayWindowRegistry?> { null }

/**
 * Registers the enclosing platform Dialog / ModalBottomSheet window with [LocalAppOverlayWindowRegistry]
 * and renders any screenshot watermark overlay routed to it inside [overlayModifier].
 */
@Composable
internal fun RegisterAppOverlayWindow(
    fullScreen: Boolean,
    canHostOverlay: Boolean = true,
    overlayModifier: Modifier = Modifier,
    windowOverride: (() -> Window?)? = null,
) {
    val registry = LocalAppOverlayWindowRegistry.current ?: return
    val view = LocalView.current
    val dark = PersonaTheme.darkTheme
    val entry = remember(registry, view, fullScreen, canHostOverlay, dark) {
        AppOverlayWindowRegistry.Entry(
            id = Any(),
            windowProvider = windowOverride ?: { findDialogWindow(view) },
            fullScreen = fullScreen,
            canHostOverlay = canHostOverlay,
            dark = dark,
        )
    }
    DisposableEffect(registry, entry) {
        registry.attach(entry)
        onDispose { registry.detach(entry) }
    }
    val overlay = if (canHostOverlay) entry.overlayContent else null
    if (overlay != null) {
        Box(overlayModifier) {
            overlay()
        }
    }
}

private fun findDialogWindow(view: View): Window? {
    var parent = view.parent
    while (parent != null) {
        if (parent is DialogWindowProvider) return parent.window
        parent = parent.parent
    }
    return null
}
