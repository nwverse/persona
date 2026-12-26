package persona.feature.chat

import persona.core.contracts.ProtocolCompatibility

private val repeatedBlankLines = Regex("\\n{3,}")

/**
 * Removes internal supervision markup from owner-visible text using [ProtocolCompatibility.stripSupervisionTags]:
 * paired `<persona-supervision ...>...</persona-supervision>` blocks, self-closing `<persona-supervision ... />`
 * and `<persona-supervision-round />` tags, and any leftover supervision open or close tag. Attribute values may
 * contain `>` inside quotes, and a self-closing tag is stripped alone. Surrounding words and their line breaks stay as
 * written, with runs of blank lines reduced to one blank line only when a marker was actually removed; text without a
 * supervision tag is returned exactly as it came.
 */
internal fun stripSupervisionMarkers(raw: String): String {
    if (!raw.contains("persona-supervision", ignoreCase = true)) return raw
    val stripped = ProtocolCompatibility.stripSupervisionTags(raw, "")
    if (stripped == raw) return raw
    return stripped.lines().joinToString("\n") { it.trimEnd() }
        .replace(repeatedBlankLines, "\n\n")
        .trim()
}
