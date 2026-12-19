package persona.core.designsystem

import androidx.compose.runtime.compositionLocalOf
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily

enum class FontScheme { Default, Songti }

internal val LocalFontScheme = compositionLocalOf { FontScheme.Default }

/** Apply the system serif to the prose base, not the shared UI levels or individual Markdown
 * tokens. Links and punctuation inherit it; explicit code spans still override the family. */
fun TextStyle.forReading(scheme: FontScheme): TextStyle =
    if (scheme == FontScheme.Songti) copy(fontFamily = FontFamily.Serif) else this
