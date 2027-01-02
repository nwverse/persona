package persona.feature.machines

import android.graphics.Bitmap
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.Machine
import persona.core.contracts.MachineBrowser
import persona.core.contracts.MachineJob
import persona.core.contracts.MachineSystem
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme
import java.io.File

/**
 * Light and dark Compose renders of the OS-aware Browser section for an older hub without Machine.os, darwin,
 * windows, linux and an explicit unknown OS, in en and zh. PNGs go to `build/browser-shots/` (never committed;
 * copy them to the out-of-repo PR evidence directory).
 */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class MachineBrowserShotsTest {
    @get:Rule val rule = createAndroidComposeRule<ComponentActivity>()

    private fun outDir(): File = File(System.getProperty("persona.shots") ?: "build/browser-shots").also { it.mkdirs() }

    private data class Shot(val name: String, val machine: Machine, val expect: Int)

    private fun machine(id: String, os: String?, systemOs: String?, name: String, browser: MachineBrowser) = Machine(
        id = id,
        name = name,
        kind = "local",
        online = true,
        os = os,
        system = systemOs?.let { MachineSystem(os = it, name = name) },
        browser = browser,
    )

    private val shots = listOf(
        Shot("absent-install",
            machine("old-mac", null, null, "Old Computer", MachineBrowser(enabled = true, installed = false)),
            R.string.machines_browser_missing),
        Shot("darwin-setup",
            machine("mac", "darwin", "darwin", "macOS 26",
                MachineBrowser(enabled = true, installed = true, setUp = false, job = MachineJob("open", "done"))),
            R.string.machines_browser_opened),
        Shot("windows-install",
            machine("win", "windows", "windows", "Windows 11", MachineBrowser(enabled = true, installed = false)),
            R.string.machines_browser_missing_windows),
        Shot("windows-setup",
            machine("win", "windows", "windows", "Windows 11", MachineBrowser(enabled = true, installed = true, setUp = false)),
            R.string.machines_browser_step_open_windows),
        Shot("windows-unready",
            machine("win", "windows", "windows", "Windows 11", MachineBrowser(enabled = true, installed = true, setUp = true, ready = false)),
            R.string.machines_browser_windows_unready_hint),
        Shot("linux-unready",
            machine("linux", "linux", "linux", "Ubuntu 24.04", MachineBrowser(enabled = true, installed = false)),
            R.string.machines_browser_linux_guidance),
        Shot("linux-ready",
            machine("linux", "linux", "linux", "Ubuntu 24.04",
                MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, version = "0.6.2", analytics = "on")),
            R.string.machines_browser_ready_linux_cdp),
        Shot("unknown-install",
            machine("bsd", "freebsd", "freebsd", "FreeBSD 14", MachineBrowser(enabled = true, installed = false)),
            R.string.machines_browser_missing_unknown),
        Shot("unknown-setup",
            machine("bsd", "freebsd", "freebsd", "FreeBSD 14", MachineBrowser(enabled = true, installed = true, setUp = false)),
            R.string.machines_browser_step_open_unknown),
        Shot("unknown-ready",
            machine("bsd", "freebsd", "freebsd", "FreeBSD 14",
                MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, analytics = "on")),
            R.string.machines_browser_analytics_on_unknown),
    )

    @Config(sdk = [35], qualifiers = "en-w360dp-h900dp-xhdpi")
    @Test fun browserSectionEnglishLightAndDark() = renderAll("en")

    @Config(sdk = [35], qualifiers = "zh-w360dp-h900dp-xhdpi")
    @Test fun browserSectionChineseLightAndDark() = renderAll("zh")

    private fun renderAll(locale: String) {
        var current by mutableStateOf(shots.first())
        var dark by mutableStateOf(false)
        rule.setContent {
            PersonaTheme(darkTheme = dark, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.testTag("shot").width(360.dp).height(820.dp).background(PersonaTheme.palette.background)) {
                    LazyColumn(Modifier.fillMaxSize()) {
                        machineBrowser(
                            machine = current.machine,
                            state = MachineHealthState(browser = current.machine.browser),
                            onSwitch = {},
                            onJob = {},
                            onRecheck = {},
                        )
                    }
                }
            }
        }
        for (shot in shots) for (isDark in listOf(false, true)) {
            rule.runOnIdle { current = shot; dark = isDark }
            rule.waitForIdle()
            val expect = rule.activity.getString(shot.expect)
            assertTrue("${shot.name} shows $expect", rule.onAllNodesWithText(expect, substring = true).fetchSemanticsNodes().isNotEmpty())
            val bitmap = rule.onNodeWithTag("shot").captureToImage().asAndroidBitmap()
            File(outDir(), "browser-${shot.name}-$locale-${if (isDark) "dark" else "light"}.png").outputStream()
                .use { bitmap.compress(Bitmap.CompressFormat.PNG, 100, it) }
        }
    }
}
