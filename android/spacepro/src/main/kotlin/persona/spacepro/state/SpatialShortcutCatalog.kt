package persona.spacepro.state

/**
 * Additional v2 hardware-keyboard shortcuts for PICO Space Pro kept separate from
 * [SpatialShortcutAction] so existing window handlers remain untouched while v2 overlays adopt them.
 */
enum class SpatialShortcutV2Action {
    ToggleCheatSheet,
    OpenSettingsShift,
    ToggleVoiceMute,
    PreviousPane,
    NextPane,
}

enum class ShortcutCategory {
    Navigation,
    VoiceAndOverlays,
    DetachedWindow,
    RemoteScreen,
}

data class ShortcutCatalogEntry(
    val id: String,
    val category: ShortcutCategory,
    val chord: String,
    val altChord: String? = null,
    val terminalSafe: Boolean = true,
)

/**
 * Pure non-hijacking v2 shortcut resolver (`android.view.KeyEvent.KEYCODE_*` constants mirrored
 * so JVM tests run without Android runtime).
 *
 * Invariants:
 * - Editing chords (`C`, `V`, `X`, `A`, `Z`) are NEVER intercepted.
 * - Alt-modified chords are NEVER intercepted.
 * - When [terminalActive] is true, `Ctrl + <key>` passes straight through to the VT terminal;
 *   only `Meta/Cmd` triggers global shortcuts.
 */
object SpatialShortcutV2Resolver {
    const val KEYCODE_SLASH = 76
    const val KEYCODE_S = 47
    const val KEYCODE_M = 41
    const val KEYCODE_LEFT_BRACKET = 71
    const val KEYCODE_RIGHT_BRACKET = 72

    private val EDITING_KEYS = setOf(
        29, // A
        31, // C
        50, // V
        52, // X
        54, // Z
    )

    fun resolveV2(
        keyCode: Int,
        metaPressed: Boolean,
        ctrlPressed: Boolean,
        altPressed: Boolean,
        shiftPressed: Boolean,
        terminalActive: Boolean = false,
    ): SpatialShortcutV2Action? {
        if (altPressed) return null
        if (keyCode in EDITING_KEYS) return null

        val primaryModifier = if (terminalActive) metaPressed else (metaPressed || ctrlPressed)
        if (!primaryModifier) return null

        if (shiftPressed) {
            return when (keyCode) {
                KEYCODE_SLASH -> SpatialShortcutV2Action.ToggleCheatSheet
                KEYCODE_S -> SpatialShortcutV2Action.OpenSettingsShift
                KEYCODE_M -> SpatialShortcutV2Action.ToggleVoiceMute
                else -> null
            }
        }

        return when (keyCode) {
            KEYCODE_SLASH -> SpatialShortcutV2Action.ToggleCheatSheet
            KEYCODE_LEFT_BRACKET -> SpatialShortcutV2Action.PreviousPane
            KEYCODE_RIGHT_BRACKET -> SpatialShortcutV2Action.NextPane
            else -> null
        }
    }

    /**
     * Resolves a chord against both v1 [SpatialKeyboardShortcuts.resolve] and v2 [resolveV2].
     * V1 takes precedence if a chord were ever shared; our tests verify zero overlap.
     */
    fun hasV1Conflict(
        keyCode: Int,
        metaPressed: Boolean,
        ctrlPressed: Boolean,
        altPressed: Boolean,
        shiftPressed: Boolean,
    ): Boolean {
        val v1 = SpatialKeyboardShortcuts.resolve(
            keyCode = keyCode,
            metaPressed = metaPressed,
            ctrlPressed = ctrlPressed,
            altPressed = altPressed,
            shiftPressed = shiftPressed,
            terminalActive = false,
            canDismissLayer = true,
        )
        val v2 = resolveV2(
            keyCode = keyCode,
            metaPressed = metaPressed,
            ctrlPressed = ctrlPressed,
            altPressed = altPressed,
            shiftPressed = shiftPressed,
            terminalActive = false,
        )
        return v1 != null && v2 != null
    }
}

/**
 * Single catalog describing every supported hardware-keyboard chord across Main Cockpit,
 * Detached Agent Window, and Remote Screen Window for the Cloud Crystal cheat-sheet overlay.
 */
object SpatialShortcutCatalog {
    val ENTRIES: List<ShortcutCatalogEntry> = listOf(
        ShortcutCatalogEntry("nav.quick_switcher", ShortcutCategory.Navigation, "Cmd/Ctrl + K"),
        ShortcutCatalogEntry("nav.assistant", ShortcutCategory.Navigation, "Cmd/Ctrl + 1"),
        ShortcutCatalogEntry("nav.agents", ShortcutCategory.Navigation, "Cmd/Ctrl + 2"),
        ShortcutCatalogEntry("nav.settings", ShortcutCategory.Navigation, "Cmd/Ctrl + ,", altChord = "Cmd/Ctrl + Shift + S"),
        ShortcutCatalogEntry("nav.sidebar", ShortcutCategory.Navigation, "Cmd/Ctrl + B"),
        ShortcutCatalogEntry("nav.new_chat", ShortcutCategory.Navigation, "Cmd/Ctrl + N"),
        ShortcutCatalogEntry("nav.prev_pane", ShortcutCategory.Navigation, "Cmd/Ctrl + ["),
        ShortcutCatalogEntry("nav.next_pane", ShortcutCategory.Navigation, "Cmd/Ctrl + ]"),
        ShortcutCatalogEntry("voice.dictation", ShortcutCategory.VoiceAndOverlays, "Cmd/Ctrl + Shift + D"),
        ShortcutCatalogEntry("voice.mute", ShortcutCategory.VoiceAndOverlays, "Cmd/Ctrl + Shift + M"),
        ShortcutCatalogEntry("overlay.cheat_sheet", ShortcutCategory.VoiceAndOverlays, "Cmd/Ctrl + /", altChord = "Cmd/Ctrl + Shift + /"),
        ShortcutCatalogEntry("overlay.dismiss", ShortcutCategory.VoiceAndOverlays, "Esc"),
        ShortcutCatalogEntry("detached.dictation", ShortcutCategory.DetachedWindow, "Cmd/Ctrl + Shift + D"),
        ShortcutCatalogEntry("detached.dismiss", ShortcutCategory.DetachedWindow, "Esc"),
        ShortcutCatalogEntry("remote.zoom_in", ShortcutCategory.RemoteScreen, "Cmd/Ctrl + +"),
        ShortcutCatalogEntry("remote.zoom_out", ShortcutCategory.RemoteScreen, "Cmd/Ctrl + -"),
        ShortcutCatalogEntry("remote.zoom_reset", ShortcutCategory.RemoteScreen, "Cmd/Ctrl + 0"),
        ShortcutCatalogEntry("remote.reload", ShortcutCategory.RemoteScreen, "Cmd/Ctrl + R"),
        ShortcutCatalogEntry("remote.dismiss", ShortcutCategory.RemoteScreen, "Esc"),
    )

    fun entriesFor(category: ShortcutCategory?): List<ShortcutCatalogEntry> =
        if (category == null) ENTRIES else ENTRIES.filter { it.category == category }
}
