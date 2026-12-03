package persona.spacepro.remote

/**
 * The exact scripts the Remote Screen WebView evaluates on the hub's `/screen` page (`window.personaScreen`, set only on a
 * page opened with `embed=1`). They carry numbers and booleans only, never user text: typed text becomes keysyms in
 * Kotlin first ([ScreenKeysyms]), so nothing typed can become script.
 *
 * [sendKeys] and [pressKey] evaluate to `"ok"`; to `"missing"` on a page from a hub older than the methods, which the
 * window reports as "update the hub"; or to `"loading"` while the page has not set `window.personaScreen` yet (its
 * screen module loads after the document), which is no reason to blame the hub.
 */
object ScreenPageScripts {
    const val OK = "ok"
    const val MISSING = "missing"
    const val LOADING = "loading"

    fun setControl(on: Boolean): String = "window.personaScreen&&window.personaScreen.setControl($on);"

    fun focus(): String = "window.personaScreen&&window.personaScreen.focus&&window.personaScreen.focus();"

    /** The answer to the page's `{ credentials: "wanted" }`: the headset keeps no sign-in, so the page shows its form. */
    fun signInWithForm(): String = "window.personaScreen&&window.personaScreen.signIn&&window.personaScreen.signIn(null);"

    fun sendKeys(keysyms: IntArray): String = probed("sendKeys", list(keysyms))

    fun pressKey(keysym: Int, modifiers: IntArray): String = probed("pressKey", "$keysym,${list(modifiers)}")

    /** Whether an `evaluateJavascript` result (a JSON value) says the page lacks the method. */
    fun isMissing(result: String?): Boolean = result?.trim()?.removeSurrounding("\"") == MISSING

    private fun probed(method: String, args: String): String =
        "window.personaScreen" +
            "?(window.personaScreen.$method?(window.personaScreen.$method($args),\"$OK\"):\"$MISSING\")" +
            ":\"$LOADING\""

    private fun list(values: IntArray): String = values.joinToString(prefix = "[", postfix = "]", separator = ",")
}
