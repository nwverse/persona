package persona.core.designsystem

import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.TextLinkStyles
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import com.mikepenz.markdown.annotator.DefaultAnnotatorSettings
import com.mikepenz.markdown.annotator.buildMarkdownAnnotatedString
import com.mikepenz.markdown.model.State
import com.mikepenz.markdown.model.markdownAnnotator
import com.mikepenz.markdown.model.parseMarkdown
import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test

class ReadingFontsTest {
    @Test fun readingChangesOnlyTheFamilyAndNeverMutatesInterfaceLevels() {
        for (style in AppStyle.entries) {
            val type = Types.of(style)
            for (original in listOf(type.body, type.callout)) {
                assertSame(original, original.forReading(FontScheme.Default))
                val reading = original.forReading(FontScheme.Songti)
                assertEquals(original.copy(fontFamily = FontFamily.Serif), reading)
            }
            assertEquals(Types.of(style), type)
        }
    }

    @Test fun onlyProseInheritsSerifAndInlineCodeOverridesIt() {
        val text = "English 中文，A𠀀! **bold** `run()`"
        val base = Types.of(AppStyle.entries.first()).body.forReading(FontScheme.Songti)
        val root = (parseMarkdown(text) as State.Success).node
        val settings = DefaultAnnotatorSettings(
            linkTextSpanStyle = TextLinkStyles(),
            codeSpanStyle = SpanStyle(fontFamily = PersonaFonts.mono),
            annotator = markdownAnnotator(),
            highlightSpanStyle = SpanStyle(),
        )
        val rendered = text.buildMarkdownAnnotatedString(root, base, settings)
        fun familyAt(word: String): FontFamily? {
            val offset = rendered.text.indexOf(word)
            return rendered.spanStyles.last { offset in it.start until it.end && it.item.fontFamily != null }.item.fontFamily
        }
        for (word in listOf("English", "中文", "𠀀", "bold")) assertEquals(FontFamily.Serif, familyAt(word))
        assertEquals(PersonaFonts.mono, familyAt("run()"))
        assertEquals("bold", rendered.spanStyles.single { it.item.fontWeight == FontWeight.Bold }
            .let { rendered.text.substring(it.start, it.end) })
    }

    @Test fun onlyTheCodeFamiliesChangeInEveryStyle() {
        for (style in AppStyle.entries) {
            val before = Types.of(style)
            val changed = before.withCodeFamily(PersonaFonts.mono)
            assertEquals(PersonaFonts.mono, changed.code.fontFamily)
            assertEquals(PersonaFonts.mono, changed.codeSmall.fontFamily)
            assertEquals(before, changed.copy(code = changed.code.copy(fontFamily = before.code.fontFamily),
                codeSmall = changed.codeSmall.copy(fontFamily = before.codeSmall.fontFamily)))
        }
    }
}
