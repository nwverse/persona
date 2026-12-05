package persona.feature.settings

import androidx.compose.runtime.Immutable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.lerp
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import persona.core.designsystem.PersonaPalette
import persona.core.designsystem.PersonaShapes
import persona.core.designsystem.Tone
import persona.core.designsystem.tone
import kotlin.math.roundToInt

/**
 * Semantic `--p-*` CSS custom properties derived from [PersonaPalette] and [PersonaShapes]
 * across all Android interface styles (Glass / Brief / Board), Light / Dark appearances,
 * and active [persona.core.designsystem.ThemeColor] / role theme overrides.
 */
@Immutable
internal data class HtmlThemeTokens(
    val dark: Boolean,
    val colorScheme: String,
    val variables: Map<String, String>,
) {
    /** Inline `<style id="persona-theme">` injected into `<head>` before any user HTML. */
    fun toCssStyleBlock(): String = buildString {
        append("<style id=\"persona-theme\">:root{color-scheme:").append(colorScheme).append(';')
        for ((name, value) in variables) {
            append(name).append(':').append(value).append(';')
        }
        append("}html,body{margin:0;padding:0;background:var(--p-surface);color:var(--p-ink);")
        append("font-family:var(--p-font-sans);-webkit-font-smoothing:antialiased;}")
        append("a{color:var(--p-accent);}</style>")
    }

    /**
     * In-place `:root` theme update script run on an already-mounted WebView when the user
     * switches Light/Dark, interface style, or theme color without destroying card state.
     */
    fun toUpdateScript(): String = buildString {
        append("(function(){var r=document.documentElement;if(!r)return;r.style.colorScheme=")
        append(jsString(colorScheme)).append(';')
        for ((name, value) in variables) {
            append("r.style.setProperty(").append(jsString(name)).append(',').append(jsString(value)).append(");")
        }
        append("})();")
    }

    /** JSON representation used in SEP-1865 `ui/initialize` and `ui/notifications/host-context-changed`. */
    fun toJsonObject(): JsonObject = buildJsonObject {
        put("colorScheme", colorScheme)
        put("dark", dark)
        put("tokens", JsonObject(variables.mapValues { (_, v) -> JsonPrimitive(v) }))
    }

    companion object {
        const val FontSans = "system-ui, -apple-system, 'Roboto', 'Noto Sans CJK SC', sans-serif"
        const val FontMono = "ui-monospace, 'Roboto Mono', monospace"

        val RequiredVariables = listOf(
            "--p-page", "--p-canvas", "--p-surface", "--p-inset", "--p-hover",
            "--p-ink", "--p-ink-2", "--p-ink-3", "--p-border", "--p-border-strong",
            "--p-accent", "--p-accent-ink", "--p-accent-tint",
            "--p-green", "--p-green-tint",
            "--p-orange", "--p-orange-tint",
            "--p-red", "--p-red-tint",
            "--p-ai", "--p-ai-tint",
            "--p-font-sans", "--p-font-mono",
            "--p-radius-card", "--p-radius-control",
        )

        fun from(palette: PersonaPalette, shapes: PersonaShapes): HtmlThemeTokens {
            val page = palette.background.copy(alpha = 1f)
            val surface = palette.surfaceOpaque.copy(alpha = 1f)
            val inset = blendOver(palette.sunken, surface)
            val hover = blendOver(palette.surfaceStrong, surface)
            val border = blendOver(palette.line, surface)
            val borderStrong = blendOver(lerp(palette.line, palette.ink3, 0.35f), surface)

            val positiveRole = palette.tone(Tone.Positive)
            val cautionRole = palette.tone(Tone.Caution)
            val dangerRole = palette.danger

            val vars = linkedMapOf(
                "--p-page" to cssHex(page),
                "--p-canvas" to cssHex(page),
                "--p-surface" to cssHex(surface),
                "--p-inset" to cssHex(inset),
                "--p-hover" to cssHex(hover),
                "--p-ink" to cssHex(blendOver(palette.ink, surface)),
                "--p-ink-2" to cssHex(blendOver(palette.ink2, surface)),
                "--p-ink-3" to cssHex(blendOver(palette.ink3, surface)),
                "--p-border" to cssHex(border),
                "--p-border-strong" to cssHex(borderStrong),
                "--p-accent" to cssHex(blendOver(palette.accent, surface)),
                "--p-accent-ink" to cssHex(blendOver(palette.onAccent, blendOver(palette.accent, surface))),
                "--p-accent-tint" to cssHex(blendOver(palette.accentSoft, surface)),
                "--p-green" to cssHex(blendOver(palette.positive, surface)),
                "--p-green-tint" to cssHex(blendOver(positiveRole.tint, surface)),
                "--p-orange" to cssHex(blendOver(palette.caution, surface)),
                "--p-orange-tint" to cssHex(blendOver(cautionRole.tint, surface)),
                "--p-red" to cssHex(blendOver(dangerRole.dot, surface)),
                "--p-red-tint" to cssHex(blendOver(dangerRole.tint, surface)),
                "--p-ai" to cssHex(blendOver(palette.ai, surface)),
                "--p-ai-tint" to cssHex(blendOver(palette.aiSoft, surface)),
                "--p-font-sans" to FontSans,
                "--p-font-mono" to FontMono,
                "--p-radius-card" to "${shapes.card.value.roundToInt()}px",
                "--p-radius-control" to "${shapes.control.value.roundToInt()}px",
            )
            return HtmlThemeTokens(
                dark = palette.dark,
                colorScheme = if (palette.dark) "dark" else "light",
                variables = vars,
            )
        }

        private fun blendOver(fg: Color, bg: Color): Color {
            if (fg.alpha >= 1f) return fg
            val a = fg.alpha.coerceIn(0f, 1f)
            return Color(
                red = fg.red * a + bg.red * (1f - a),
                green = fg.green * a + bg.green * (1f - a),
                blue = fg.blue * a + bg.blue * (1f - a),
                alpha = 1f,
            )
        }

        private fun cssHex(color: Color): String {
            val r = (color.red.coerceIn(0f, 1f) * 255f).roundToInt()
            val g = (color.green.coerceIn(0f, 1f) * 255f).roundToInt()
            val b = (color.blue.coerceIn(0f, 1f) * 255f).roundToInt()
            return String.format(java.util.Locale.US, "#%02x%02x%02x", r, g, b)
        }

        private fun jsString(raw: String): String = buildString(raw.length + 2) {
            append('\'')
            for (c in raw) {
                when (c) {
                    '\\' -> append("\\\\")
                    '\'' -> append("\\'")
                    '\n' -> append("\\n")
                    '\r' -> append("\\r")
                    '<' -> append("\\u003c")
                    '>' -> append("\\u003e")
                    else -> append(c)
                }
            }
            append('\'')
        }
    }
}
