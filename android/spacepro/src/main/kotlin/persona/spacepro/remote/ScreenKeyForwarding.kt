package persona.spacepro.remote

/**
 * Which key presses the Remote Screen window hands to its page while Compose, not the WebView, holds focus. Only
 * typing keys go: system keys (Back, Home, volume, media) and controller buttons stay with the system, or the first
 * press after focus leaves the page would be swallowed.
 */
object ScreenKeyForwarding {
    fun forwards(viewOnly: Boolean, pageFocused: Boolean, systemKey: Boolean, gamepadButton: Boolean): Boolean =
        !viewOnly && !pageFocused && !systemKey && !gamepadButton
}
