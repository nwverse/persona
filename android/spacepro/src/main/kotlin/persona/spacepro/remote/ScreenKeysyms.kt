package persona.spacepro.remote

/**
 * X11 keysyms (RFC 6143 §7.5.4) the hub's `/screen` page sends to the computer for the headset's Type bar and chord
 * buttons. Printable Latin-1 is itself, anything else is X11's Unicode keysym (0x01000000 + its code point): the same rule
 * as the web page's `keysymsOf` (web/src/modules/screen-share/screen.ts) and the Apple client. A hardware keyboard does
 * not come through here: its key events go to the WebView, whose page maps them itself.
 */
object ScreenKeysyms {
    const val RETURN = 0xff0d
    const val TAB = 0xff09
    const val ESCAPE = 0xff1b

    /** ⌘ on a Mac, as the Apple client sends it. */
    const val SUPER_L = 0xffeb

    private const val UNICODE_BASE = 0x0100_0000

    /** One code point as a keysym; line breaks are Return and a tab is Tab. */
    fun ofCodePoint(cp: Int): Int = when {
        cp == '\n'.code || cp == '\r'.code -> RETURN
        cp == '\t'.code -> TAB
        cp in 0x20..0x7e || cp in 0xa0..0xff -> cp
        else -> UNICODE_BASE + cp
    }

    /** Text as keysyms, one per code point (so emoji and other astral characters stay whole), then Return when [enter]. */
    fun ofText(text: String, enter: Boolean): IntArray {
        val out = ArrayList<Int>(text.length + 1)
        var i = 0
        while (i < text.length) {
            val cp = text.codePointAt(i)
            val _ = out.add(ofCodePoint(cp))
            i += Character.charCount(cp)
        }
        if (enter) {
            val _ = out.add(RETURN)
        }
        return out.toIntArray()
    }
}
