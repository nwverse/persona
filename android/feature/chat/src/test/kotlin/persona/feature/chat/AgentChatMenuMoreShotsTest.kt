package persona.feature.chat

import android.graphics.Bitmap
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionTodo
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.SessionLinkLookup
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.WindowLayout
import persona.core.domain.sort.SideRollup

/**
 * Captures Robolectric Native Graphics comparison shots for the single-Agent chat menu (#13396):
 * top-level sheet and its More secondary sheet in Light and Dark, phone and tablet, EN and ZH.
 * Output dir defaults to build/chat-menu-more-shots (or -Dpersona.shots / PERSONA_SHOTS). Never commit PNGs.
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class AgentChatMenuMoreShotsTest {
    @get:Rule val rule = createComposeRule()

    private val stubActions = object : ChatActions {
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun lookupLink(session: Session) = SessionLinkLookup(session)
    }

    private fun outDir(): File = File(
        System.getProperty("persona.shots") ?: System.getenv("PERSONA_SHOTS") ?: "build/chat-menu-more-shots",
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

    private fun captureChatMenu(tag: String, regular: Boolean, zh: Boolean) {
        val session = sampleSession(zh)
        val machine = Machine("mac-demo", if (zh) "工作站" else "Workstation", online = true)
        val moreLabel = if (zh) "更多" else "More"
        var dark by mutableStateOf(false)
        val menuOpen = mutableStateOf(true)
        rule.setContent {
            CompositionLocalProvider(LocalWindowLayout provides WindowLayout(regular = regular)) {
                PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                    val scope = rememberCoroutineScope()
                    val resources = LocalResources.current
                    val chrome = remember { ChatChromeState(resources, stubActions, scope, {}, {}) }
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        ChatHeader(
                            session = session,
                            machine = machine,
                            sessions = listOf(session),
                            state = chrome,
                            connection = ConnectionState.Online,
                            readOnly = false,
                            onBack = {},
                            onOpenSession = {},
                            onConnectionDetails = {},
                            onOverlay = {},
                            onFiles = {},
                            onGit = {},
                            onSearch = {},
                            onBackgroundTasks = {},
                            onOpenTodo = {},
                            agentShares = { ShareModelApi() },
                            onTerminal = {},
                            sideRollup = SideRollup(count = 2, needsYou = true),
                            onOpenSide = {},
                            onForkSession = {},
                            menuOpen = menuOpen,
                        )
                    }
                }
            }
        }
        for (d in listOf(false, true)) {
            val theme = if (d) "dark" else "light"
            rule.runOnIdle { dark = d; menuOpen.value = true }
            rule.waitForIdle()
            repeat(4) { rule.mainClock.advanceTimeByFrame(); rule.waitForIdle() }
            val topBmp = rule.onNode(isDialog()).captureToImage().asAndroidBitmap()
            File(outDir(), "chat-header-$tag-$theme.png").outputStream().use {
                assertTrue(topBmp.compress(Bitmap.CompressFormat.PNG, 100, it))
            }

            rule.onNodeWithText(moreLabel).performClick()
            rule.waitForIdle()
            repeat(4) { rule.mainClock.advanceTimeByFrame(); rule.waitForIdle() }
            val moreBmp = rule.onNode(isDialog()).captureToImage().asAndroidBitmap()
            File(outDir(), "chat-header-more-$tag-$theme.png").outputStream().use {
                assertTrue(moreBmp.compress(Bitmap.CompressFormat.PNG, 100, it))
            }
            // Dismiss More sheet before switching theme.
            rule.runOnIdle { menuOpen.value = false }
            rule.waitForIdle()
        }
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h860dp-xhdpi")
    @Test fun phoneEnglish() = captureChatMenu("phone-en", regular = false, zh = false)

    @Config(sdk = [35], qualifiers = "zh-w400dp-h860dp-xhdpi")
    @Test fun phoneChinese() = captureChatMenu("phone-zh", regular = false, zh = true)

    @Config(sdk = [35], qualifiers = "en-w900dp-h900dp-xhdpi")
    @Test fun tabletEnglish() = captureChatMenu("tablet-en", regular = true, zh = false)

    @Config(sdk = [35], qualifiers = "zh-w900dp-h900dp-xhdpi")
    @Test fun tabletChinese() = captureChatMenu("tablet-zh", regular = true, zh = true)
}
