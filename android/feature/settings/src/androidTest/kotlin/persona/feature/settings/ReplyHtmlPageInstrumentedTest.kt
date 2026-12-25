package persona.feature.settings

import android.view.View
import android.view.ViewGroup
import android.webkit.WebView
import androidx.activity.ComponentActivity
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.compositeOver
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.abs
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import persona.core.designsystem.JCard
import persona.core.designsystem.PersonaTheme

/** A reply's HTML page (#41216) in a real WebView: its height, its colors in light and dark, its full screen, and that nothing in it answers. */
@RunWith(AndroidJUnit4::class)
class ReplyHtmlPageInstrumentedTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private var dark by mutableStateOf(false)
    private var html by mutableStateOf("")
    private var fullScreen by mutableStateOf(false)
    private var surface = 0

    /** As an agent's page asks for colors: by the names the app gives, on a body without a margin. */
    private fun page(height: Int, more: String = "") = "<!doctype html><html><head><style>body{margin:0;background:var(--p-surface);color:var(--p-ink)}" +
        "#box{height:${height}px}</style></head><body><div id=\"box\">page</div>$more</body></html>"

    private fun show(first: String) {
        html = first
        rule.setContent {
            PersonaTheme(darkTheme = dark) {
                val palette = PersonaTheme.palette
                surface = palette.surface.compositeOver(palette.background).toArgb()
                Column(Modifier.verticalScroll(rememberScrollState())) {
                    JCard(Modifier.testTag("card"), padding = androidx.compose.ui.unit.Dp(0f)) { ReplyHtmlPage("Latency", html, fullScreen) { fullScreen = it } }
                }
            }
        }
    }

    private fun cardHeightDp(): Float = rule.onNodeWithTag("card").fetchSemanticsNode().size.height / rule.density.density

    private fun webViews(root: View? = rule.activity.window.decorView): List<WebView> = when (root) {
        is WebView -> listOf(root)
        is ViewGroup -> (0 until root.childCount).flatMap { webViews(root.getChildAt(it)) }
        else -> emptyList()
    }

    private fun evaluate(script: String): String {
        val answer = AtomicReference("")
        val done = CountDownLatch(1)
        InstrumentationRegistry.getInstrumentation().runOnMainSync {
            webViews().single().evaluateJavascript(script) { answer.set(it); done.countDown() }
        }
        assertTrue("the page answers", done.await(10, TimeUnit.SECONDS))
        return answer.get().trim('"')
    }

    private fun hex(argb: Int) = String.format("#%06x", argb and 0xFFFFFF)

    @Test fun aPageIsAsTallAsWhatItDraws() {
        show(page(300))
        rule.waitUntil(15_000) { abs(cardHeightDp() - 300) < 1.5f }
        // What it draws grows, as after a tap in it: the card follows.
        evaluate("document.getElementById('box').style.height='420px'")
        rule.waitUntil(5_000) { abs(cardHeightDp() - 420) < 1.5f }
    }

    @Test fun aPageTallerThanACardIsCutAndOpensWhole() {
        show(page(2_000))
        rule.waitUntil(15_000) { cardHeightDp() > AssistantHtmlSandbox.MaxHeightDp }
        val cut = cardHeightDp()
        rule.onNodeWithText("See the whole page").performScrollTo().performClick()
        rule.waitUntil(5_000) { fullScreen }
        rule.waitUntil(5_000) { webViews().isEmpty() } // the card's own page rests while the other fills the screen
        assertEquals(cut, cardHeightDp(), 1.5f)
    }

    @Test fun aPageFollowsTheAppsTheme() {
        show(page(300, "<script>document.title=getComputedStyle(document.documentElement).getPropertyValue('--p-surface').trim()</script>"))
        rule.waitUntil(15_000) { webViews().isNotEmpty() && evaluate("document.title") == hex(surface) }
        val light = surface
        dark = true
        rule.waitForIdle()
        assertNotEquals(light, surface)
        // Started again: its script reads the colors there are now.
        rule.waitUntil(15_000) { webViews().isNotEmpty() && evaluate("document.title") == hex(surface) }
    }

    /** persona.reply and persona.open belong to an assistant's cards: a page of a reply gets no answer and shows no question. */
    @Test fun nothingInThePageAnswers() {
        show(page(300, "<script>persona.reply('Do it');persona.open('https://example.com');document.title='asked'</script>"))
        rule.waitUntil(15_000) { webViews().isNotEmpty() && evaluate("document.title") == "asked" }
        rule.waitForIdle()
        rule.onNodeWithText("Do it", substring = true).assertDoesNotExist()
        rule.onNodeWithText("example.com", substring = true).assertDoesNotExist()
    }
}
