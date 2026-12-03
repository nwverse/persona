package persona.spacepro.remote

/**
 * X11 keysyms (RFC 6143 §7.5.4) the hub's `/screen` page sends to the computer for the headset's Type bar and chord
 * buttons. Printable Latin-1 is itself, anything else is X11's Unicode keysym (0x01000000 + its code point): the same rule
 * as the web page's `keysymsOf` (web/src/modules/screen-share/screen.ts) and the Apple client. Takes Android key codes and
 * meta states as plain integers so it runs in JVM tests; the constants equal `android.view.KeyEvent`'s.
 */
object ScreenKeysyms {
    const val RETURN = 0xff0d
    const val TAB = 0xff09
    const val ESCAPE = 0xff1b
    const val BACKSPACE = 0xff08
    const val DELETE = 0xffff
    const val HOME = 0xff50
    const val LEFT = 0xff51
    const val UP = 0xff52
    const val RIGHT = 0xff53
    const val DOWN = 0xff54
    const val PAGE_UP = 0xff55
    const val PAGE_DOWN = 0xff56
    const val END = 0xff57
    const val INSERT = 0xff63
    const val F1 = 0xffbe

    const val SHIFT_L = 0xffe1
    const val CONTROL_L = 0xffe3
    const val ALT_L = 0xffe9

    /** ⌘ on a Mac, as the Apple client sends it. */
    const val SUPER_L = 0xffeb

    const val META_SHIFT_ON = 0x1
    const val META_ALT_ON = 0x2
    const val META_CTRL_ON = 0x1000
    const val META_META_ON = 0x10000

    private const val UNICODE_BASE = 0x0100_0000

    private val keyCodes: Map<Int, Int> = buildMap {
        put(66, RETURN) // KEYCODE_ENTER
        put(160, RETURN) // KEYCODE_NUMPAD_ENTER
        put(61, TAB) // KEYCODE_TAB
        put(111, ESCAPE) // KEYCODE_ESCAPE
        put(67, BACKSPACE) // KEYCODE_DEL
        put(112, DELETE) // KEYCODE_FORWARD_DEL
        put(122, HOME) // KEYCODE_MOVE_HOME
        put(21, LEFT) // KEYCODE_DPAD_LEFT
        put(19, UP) // KEYCODE_DPAD_UP
        put(22, RIGHT) // KEYCODE_DPAD_RIGHT
        put(20, DOWN) // KEYCODE_DPAD_DOWN
        put(92, PAGE_UP) // KEYCODE_PAGE_UP
        put(93, PAGE_DOWN) // KEYCODE_PAGE_DOWN
        put(123, END) // KEYCODE_MOVE_END
        put(124, INSERT) // KEYCODE_INSERT
        for (i in 0 until 12) put(131 + i, F1 + i) // KEYCODE_F1..KEYCODE_F12
    }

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

    /** A non-printing key's keysym, or null for keys the page maps itself (letters, digits, space, modifiers). */
    fun ofKeyCode(keyCode: Int): Int? = keyCodes[keyCode]

    /** The modifier keysyms a meta state holds, always in the order Shift, Control, Alt, Super. */
    fun modifiers(metaState: Int): IntArray = buildList {
        if (metaState and META_SHIFT_ON != 0) add(SHIFT_L)
        if (metaState and META_CTRL_ON != 0) add(CONTROL_L)
        if (metaState and META_ALT_ON != 0) add(ALT_L)
        if (metaState and META_META_ON != 0) add(SUPER_L)
    }.toIntArray()
}
