package persona.feature.agents

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.LoopInfo
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionTodo
import persona.core.designsystem.AppStyle
import persona.core.designsystem.JAction
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout
import persona.core.domain.sort.AgentSession

/**
 * Captures Robolectric Native Graphics comparison shots for the single-Agent row menu (#13396):
 * top-level sheet and its More secondary sheet in Light and Dark, phone and tablet, EN and ZH.
 * Output dir defaults to build/agent-menu-more-shots (or -Dpersona.shots / PERSONA_SHOTS). Never commit PNGs.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class AgentMenuMoreShotsTest {
    @get:Rule val rule = createComposeRule()

    private fun outDir(): File = File(
        System.getProperty("persona.shots") ?: System.getenv("PERSONA_SHOTS") ?: "build/agent-menu-more-shots",
    ).also { it.mkdirs() }

    private fun sampleSession(zh: Boolean) = Session(
        machineId = "mac-demo",
        sessionId = "sess-demo-1",
        title = if (zh) "整理网络同步层测试" else "Refactor sync layer tests",
        cwd = "/workspace/demo-app",
        status = "working",
        state = "working",
        paneId = "w1:p1",
        agent = "claude",
        spaceKind = "herdr",
        todo = SessionTodo(id = "todo-1", title = if (zh) "发布前回归" else "Release checklist"),
        loop = LoopInfo(intervalSeconds = 300),
        capabilities = SessionCapabilities(
            read = true,
            send = true,
            attach = true,
            interrupt = true,
            rename = true,
            close = true,
            terminal = true,
        ),
    )

    private fun captureRowMenu(tag: String, regular: Boolean, zh: Boolean) {
        val row = AgentSession(sampleSession(zh))
        var dark by mutableStateOf(false)
        var showingMore by mutableStateOf(false)
        rule.setContent {
            CompositionLocalProvider(LocalWindowLayout provides WindowLayout(regular = regular)) {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        val layout = AgentSessionMenuItems(
                            row = row,
                            pinned = false,
                            muted = false,
                            busy = false,
                            onOpen = {},
                            onPin = {},
                            onMute = {},
                            onRead = {},
                            onRename = {},
                            onStopLoop = {},
                            onHandoff = {},
                            onClose = {},
                            onAttach = {},
                            onShare = {},
                            onFork = {},
                            onInterrupt = {},
                            onLinkTodo = {},
                            onUnlinkTodo = {},
                            onDelete = {},
                            archive = JAction(if (zh) "归档会话" else "Archive session") {},
                        )
                        AgentSessionMenuSheet(
                            layout = layout,
                            showingMore = showingMore,
                            title = row.session.title,
                            onExpand = { showingMore = true },
                            onDismiss = {},
                        )
                    }
                }
            }
        }
        for (more in listOf(false, true)) for (d in listOf(false, true)) {
            rule.runOnIdle { showingMore = more; dark = d }
            rule.waitForIdle()
            repeat(4) { rule.mainClock.advanceTimeByFrame(); rule.waitForIdle() }
            val bmp = rule.onNode(isDialog()).captureToImage().asAndroidBitmap()
            val prefix = if (more) "agent-row-more" else "agent-row"
            val out = File(outDir(), "$prefix-$tag-${if (d) "dark" else "light"}.png")
            out.outputStream().use { assertTrue(bmp.compress(Bitmap.CompressFormat.PNG, 100, it)) }
        }
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h860dp-xhdpi")
    @Test fun phoneEnglish() = captureRowMenu("phone-en", regular = false, zh = false)

    @Config(sdk = [35], qualifiers = "zh-w400dp-h860dp-xhdpi")
    @Test fun phoneChinese() = captureRowMenu("phone-zh", regular = false, zh = true)

    @Config(sdk = [35], qualifiers = "en-w900dp-h900dp-xhdpi")
    @Test fun tabletEnglish() = captureRowMenu("tablet-en", regular = true, zh = false)

    @Config(sdk = [35], qualifiers = "zh-w900dp-h900dp-xhdpi")
    @Test fun tabletChinese() = captureRowMenu("tablet-zh", regular = true, zh = true)
}
