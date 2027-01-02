package persona.feature.machines

import android.content.res.Resources
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.serialization.json.JsonElement
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import persona.core.contracts.Machine
import persona.core.contracts.MachineBrowser
import persona.core.contracts.MachineJob
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ClaudeSetting
import persona.core.contracts.api.DoctorReport
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.MachineManagement

/** OS normalization and view selection for the Browser section (web PR #53469, Apple PR #53510). */
class MachineBrowserOsTest {
    @Test fun browserOsNormalizesExplicitValuesLikeTheWebSection() {
        listOf("darwin", "Darwin", " darwin ", "macos", "macOS", "mac", " MAC ").forEach {
            assertEquals("os=$it", BrowserOS.Darwin, browserOS(it))
        }
        listOf("linux", "Linux", " LINUX ").forEach {
            assertEquals("os=$it", BrowserOS.Linux, browserOS(it))
        }
        listOf("windows", "Windows", "win", "win32", "WIN64", " windows 11 ").forEach {
            assertEquals("os=$it", BrowserOS.Windows, browserOS(it))
        }
        listOf("freebsd", "ubuntu", "unknown", "darwin-x", "macosx", "osx").forEach {
            assertEquals("os=$it", BrowserOS.Unknown, browserOS(it))
        }
    }

    @Test fun machineOsFallsBackToSystemOsThenDarwinForOlderHubs() {
        // Older hubs omit Machine.os and project the browser only for Macs: the existing macOS copy stays.
        assertEquals(BrowserOS.Darwin, machineBrowserOS(null, null))
        assertEquals(BrowserOS.Darwin, machineBrowserOS(null, ""))
        assertEquals(BrowserOS.Darwin, machineBrowserOS("", ""))
        assertEquals(BrowserOS.Darwin, machineBrowserOS("   ", "  "))
        // An empty Machine.os falls back to Machine.system.os.
        assertEquals(BrowserOS.Windows, machineBrowserOS("", "windows"))
        assertEquals(BrowserOS.Linux, machineBrowserOS("  ", " linux "))
        assertEquals(BrowserOS.Darwin, machineBrowserOS("", "darwin"))
        assertEquals(BrowserOS.Unknown, machineBrowserOS("", "freebsd"))
        assertEquals(BrowserOS.Unknown, machineBrowserOS(null, "unknown"))
        // An explicit Machine.os wins over Machine.system.os, even when unrecognized.
        assertEquals(BrowserOS.Windows, machineBrowserOS("windows", "darwin"))
        assertEquals(BrowserOS.Linux, machineBrowserOS("linux", "darwin"))
        assertEquals(BrowserOS.Unknown, machineBrowserOS("freebsd", "darwin"))
        assertEquals(BrowserOS.Unknown, machineBrowserOS("unknown", "darwin"))
        // Explicit unrecognized values never fall back to Darwin.
        assertEquals(BrowserOS.Unknown, machineBrowserOS("freebsd"))
        assertEquals(BrowserOS.Unknown, machineBrowserOS("unknown"))
    }

    @Test fun browserViewKindsFollowTheOs() {
        val missing = MachineBrowser(enabled = true, installed = false)
        assertTrue(browserView(missing, online = true, os = BrowserOS.Darwin) is BrowserView.Install)
        assertTrue(browserView(missing, online = true, os = BrowserOS.Windows) is BrowserView.Install)
        assertTrue(browserView(missing, online = true, os = BrowserOS.Unknown) is BrowserView.Install)
        assertTrue("linux has no ego lite install", browserView(missing, online = true, os = BrowserOS.Linux) is BrowserView.Unready)
        assertTrue(browserView(missing, online = false, os = BrowserOS.Windows) is BrowserView.Offline)

        val installing = MachineBrowser(enabled = true, installed = false, job = MachineJob("install", "running", step = "Downloading"))
        assertTrue(browserView(installing, online = true, os = BrowserOS.Windows) is BrowserView.Installing)
        assertTrue(browserView(installing, online = true, os = BrowserOS.Linux) is BrowserView.Unready)

        val setup = MachineBrowser(enabled = true, installed = true, setUp = false)
        assertTrue(browserView(setup, online = true, os = BrowserOS.Windows) is BrowserView.Setup)
        assertTrue(browserView(setup, online = true, os = BrowserOS.Darwin) is BrowserView.Setup)
        assertTrue(browserView(setup, online = true, os = BrowserOS.Linux) is BrowserView.Unready)

        val ready = MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, analytics = "on")
        assertTrue(browserView(ready, online = true, os = BrowserOS.Windows) is BrowserView.Ready)
        assertTrue(browserView(ready, online = true, os = BrowserOS.Linux) is BrowserView.Ready)
        assertTrue(browserView(ready.copy(ready = false), online = true, os = BrowserOS.Windows) is BrowserView.Unready)
    }

    @Test fun browserWatchingFollowsTheOsAndStopsOnLinux() {
        val installing = MachineBrowser(enabled = true, installed = false, job = MachineJob("install", "running"))
        assertTrue(browserWatching(installing, online = true, os = BrowserOS.Darwin))
        assertTrue(browserWatching(installing, online = true, os = BrowserOS.Windows))
        assertTrue(browserWatching(installing, online = true, os = BrowserOS.Unknown))
        assertFalse("linux has no ego lite jobs", browserWatching(installing, online = true, os = BrowserOS.Linux))
        val opening = MachineBrowser(enabled = true, installed = true, setUp = false, job = MachineJob("open", "done"))
        assertTrue(browserWatching(opening, online = true, os = BrowserOS.Windows))
        assertFalse(browserWatching(opening, online = true, os = BrowserOS.Linux))
        assertFalse(browserWatching(installing, online = false, os = BrowserOS.Darwin))
        assertFalse(browserWatching(installing.copy(enabled = false), online = true, os = BrowserOS.Darwin))
        val ready = MachineBrowser(enabled = true, installed = true, setUp = true, ready = true)
        assertFalse(browserWatching(ready, online = true, os = BrowserOS.Darwin))
    }

    @Test fun viewModelWatchesBrowserUsesTheResolvedMachineOs() {
        val model = MachineHealthViewModel(StubApi())
        model.browserFromList(MachineBrowser(enabled = true, installed = false, job = MachineJob("install", "running")))
        assertTrue(model.watchesBrowser(online = true, os = "darwin"))
        assertTrue(model.watchesBrowser(online = true, os = "windows"))
        assertTrue("absent os is an older hub Mac", model.watchesBrowser(online = true, os = null))
        assertTrue("explicit unrecognized os is not linux", model.watchesBrowser(online = true, os = "freebsd"))
        assertFalse(model.watchesBrowser(online = true, os = "linux"))
        assertFalse("empty Machine.os falls back to system.os", model.watchesBrowser(online = true, os = "", systemOs = "linux"))
        assertFalse(model.watchesBrowser(online = true, os = "  ", systemOs = "linux"))
        assertTrue(model.watchesBrowser(online = true, os = "", systemOs = "windows"))
        assertTrue("older hub with no system.os stays on macOS copy", model.watchesBrowser(online = true, os = null, systemOs = null))
    }

    private class StubApi : MachineManagement {
        override suspend fun launchers(machineId: String) = emptyList<AgentLauncher>()
        override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean) = LauncherQuotaAnswer()
        override suspend fun reconnect(machineId: String) = Unit
        override suspend fun deploy(machineId: String) = Unit
        override suspend fun herdr(machineId: String): HerdrState = error("unused")
        override suspend fun startHerdr(machineId: String): HerdrState = error("unused")
        override suspend fun setEngine(machineId: String, engine: String) = Machine(machineId)
        override suspend fun claudeSettings(machineId: String) = emptyList<ClaudeSetting>()
        override suspend fun setClaudeSetting(machineId: String, key: String, value: JsonElement) = emptyList<ClaudeSetting>()
        override suspend fun codexSettings(machineId: String) = emptyList<ClaudeSetting>()
        override suspend fun setCodexSetting(machineId: String, key: String, value: JsonElement) = emptyList<ClaudeSetting>()
        override suspend fun doctor(machineId: String) = DoctorReport(checks = emptyList())
    }
}

/** The Browser section's copy across en, zh and ja: darwin and absent Machine.os keep the macOS copy; windows, linux and explicit unknown never show it. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class MachineBrowserOsCopyTest {
    @Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
    @Test fun englishCopyIsOsAware() = verifyLocale(ENGLISH)

    @Config(sdk = [35], qualifiers = "zh-w400dp-h900dp-xhdpi")
    @Test fun simplifiedChineseCopyIsOsAware() = verifyLocale(CHINESE)

    @Config(sdk = [35], qualifiers = "ja-w400dp-h900dp-xhdpi")
    @Test fun japaneseCopyIsOsAware() = verifyLocale(JAPANESE)

    private fun verifyLocale(expected: LocaleExpect) {
        val res = RuntimeEnvironment.getApplication().resources

        // darwin keeps the existing macOS copy verbatim.
        val darwinInstall = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = BrowserOS.Darwin) as BrowserView.Install
        assertEquals(expected.darwinMissing, darwinInstall.text.resolve(res))
        assertEquals(expected.darwinInstallNote, darwinInstall.note.resolve(res))
        val darwinSetup = browserView(MachineBrowser(enabled = true, installed = true, setUp = false, job = MachineJob("open", "done")),
            online = true, os = BrowserOS.Darwin) as BrowserView.Setup
        assertEquals(expected.darwinOpened, darwinSetup.text.resolve(res))
        assertEquals(expected.darwinStepOpen, darwinSetup.steps[0].text.resolve(res))
        assertTrue(darwinSetup.steps[1].text.resolve(res).contains(expected.darwinStepImportHas))
        val darwinReady = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, version = "0.6.2", analytics = "on"),
            online = true, os = BrowserOS.Darwin) as BrowserView.Ready
        assertEquals(expected.darwinReadyVersion, darwinReady.text.resolve(res))
        assertTrue(darwinReady.steps.last().text.resolve(res).contains(expected.darwinAnalyticsOnHas))
        val darwinPlain = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true),
            online = true, os = BrowserOS.Darwin) as BrowserView.Ready
        assertEquals(expected.darwinReady, darwinPlain.text.resolve(res))
        assertTrue("darwin keeps its macOS copy", allCopy(res, BrowserOS.Darwin).any { it.contains("Mac") })

        // Older hubs omit Machine.os (and often Machine.system): the existing macOS copy stays.
        for ((os, systemOs) in listOf(null to null, "" to "", "   " to "  ", null to "")) {
            val resolved = machineBrowserOS(os, systemOs)
            assertEquals("os=$os systemOs=$systemOs", BrowserOS.Darwin, resolved)
            val absentInstall = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = resolved) as BrowserView.Install
            assertEquals(expected.darwinMissing, absentInstall.text.resolve(res))
            assertEquals(expected.darwinInstallNote, absentInstall.note.resolve(res))
            assertTrue("absent os keeps its macOS copy", allCopy(res, resolved).any { it.contains("Mac") })
        }

        // An empty Machine.os falls back to Machine.system.os.
        val fromWindowsSystem = machineBrowserOS("", "windows")
        assertEquals(BrowserOS.Windows, fromWindowsSystem)
        val fromWindowsInstall = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = fromWindowsSystem) as BrowserView.Install
        assertEquals(res.getString(R.string.machines_browser_missing_windows), fromWindowsInstall.text.resolve(res))
        val fromLinuxSystem = machineBrowserOS("  ", "linux")
        assertEquals(BrowserOS.Linux, fromLinuxSystem)
        assertTrue(browserView(MachineBrowser(enabled = true, installed = false), online = true, os = fromLinuxSystem) is BrowserView.Unready)
        val fromDarwinSystem = machineBrowserOS("", "darwin")
        assertEquals(BrowserOS.Darwin, fromDarwinSystem)
        val fromDarwinInstall = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = fromDarwinSystem) as BrowserView.Install
        assertEquals(expected.darwinMissing, fromDarwinInstall.text.resolve(res))
        val fromFreebsdSystem = machineBrowserOS("", "freebsd")
        assertEquals(BrowserOS.Unknown, fromFreebsdSystem)
        val fromFreebsdInstall = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = fromFreebsdSystem) as BrowserView.Install
        assertEquals(expected.unknownMissing, fromFreebsdInstall.text.resolve(res))

        // Explicit unrecognized values resolve to Unknown and never fall back to the macOS copy.
        for (explicit in listOf("freebsd", "unknown")) {
            assertEquals("os=$explicit", BrowserOS.Unknown, machineBrowserOS(explicit, null))
            assertEquals("os=$explicit with system.os=darwin", BrowserOS.Unknown, machineBrowserOS(explicit, "darwin"))
            for (text in allCopy(res, machineBrowserOS(explicit, null))) {
                for (phrase in MAC_ONLY_PHRASES) {
                    assertFalse("$explicit copy mentions \"$phrase\": $text", text.contains(phrase))
                }
            }
        }

        // windows, linux and unknown never show a macOS-only phrase.
        for (os in listOf(BrowserOS.Windows, BrowserOS.Linux, BrowserOS.Unknown)) {
            val texts = allCopy(res, os)
            assertTrue("no empty copy for $os", texts.isNotEmpty())
            for (text in texts) {
                for (phrase in MAC_ONLY_PHRASES) {
                    assertFalse("$os copy mentions \"$phrase\": $text", text.contains(phrase))
                }
            }
        }

        // Windows: ego lite install through winget, Windows setup and desktop hints.
        val windows = browserOS("windows")
        val windowsInstall = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = windows) as BrowserView.Install
        assertEquals(res.getString(R.string.machines_browser_missing_windows), windowsInstall.text.resolve(res))
        assertTrue(windowsInstall.note.resolve(res).contains(expected.windowsInstallNoteHas))
        val windowsSetup = browserView(MachineBrowser(enabled = true, installed = true, setUp = false), online = true, os = windows) as BrowserView.Setup
        assertTrue(windowsSetup.steps[0].text.resolve(res).contains(expected.windowsStepOpenHas))
        assertEquals(res.getString(R.string.machines_browser_step_import_generic), windowsSetup.steps[1].text.resolve(res))
        val windowsUnready = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = false),
            online = true, os = windows) as BrowserView.Unready
        assertEquals(res.getString(R.string.machines_browser_not_ready), windowsUnready.text.resolve(res))
        assertTrue(windowsUnready.hint!!.resolve(res).contains(expected.windowsHintHas))
        val windowsReady = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, analytics = "on"),
            online = true, os = windows) as BrowserView.Ready
        assertTrue(windowsReady.steps.last().text.resolve(res).contains(expected.windowsAnalyticsOnHas))

        // Linux: local Chromium CDP guidance and ready copy, never ego lite install or setup steps.
        val linux = browserOS("linux")
        val linuxUnready = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = linux) as BrowserView.Unready
        assertEquals(res.getString(R.string.machines_browser_not_ready_linux), linuxUnready.text.resolve(res))
        val guidance = linuxUnready.hint!!.resolve(res)
        for (part in expected.linuxGuidanceHas) assertTrue("linux guidance misses \"$part\": $guidance", guidance.contains(part))
        val linuxReady = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, version = "0.6.2", analytics = "on"),
            online = true, os = linux) as BrowserView.Ready
        assertEquals("${expected.linuxReady} · 0.6.2", linuxReady.text.resolve(res))
        assertFalse(linuxReady.text.resolve(res).contains("ego lite"))
        assertEquals(1, linuxReady.steps.size)
        assertEquals(expected.linuxCdpStep, linuxReady.steps[0].text.resolve(res))
        assertTrue(linuxReady.recheck)
        val linuxPlain = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true),
            online = true, os = linux) as BrowserView.Ready
        assertEquals(expected.linuxReady, linuxPlain.text.resolve(res))

        // Unknown: an explicitly reported unrecognized OS gets safe generic ego lite guidance without any macOS copy.
        val unknown = machineBrowserOS("freebsd", null)
        assertEquals(BrowserOS.Unknown, unknown)
        val unknownInstall = browserView(MachineBrowser(enabled = true, installed = false), online = true, os = unknown) as BrowserView.Install
        assertEquals(expected.unknownMissing, unknownInstall.text.resolve(res))
        assertTrue(unknownInstall.note.resolve(res).contains(expected.unknownInstallNoteHas))
        val unknownSetup = browserView(MachineBrowser(enabled = true, installed = true, setUp = false), online = true, os = unknown) as BrowserView.Setup
        assertEquals(res.getString(R.string.machines_browser_step_open_unknown), unknownSetup.steps[0].text.resolve(res))
        assertEquals(res.getString(R.string.machines_browser_step_import_generic), unknownSetup.steps[1].text.resolve(res))
        val unknownUnready = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = false),
            online = true, os = unknown) as BrowserView.Unready
        assertEquals(res.getString(R.string.machines_browser_not_ready_unknown), unknownUnready.text.resolve(res))
        assertNull(unknownUnready.hint)
        val unknownReady = browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, analytics = "on"),
            online = true, os = unknown) as BrowserView.Ready
        assertEquals(res.getString(R.string.machines_browser_analytics_on_unknown), unknownReady.steps.last().text.resolve(res))
    }

    private fun allCopy(res: Resources, os: BrowserOS): List<String> {
        val views = listOf(
            browserView(MachineBrowser(enabled = true), online = false, os = os),
            browserView(MachineBrowser(enabled = true), online = false, os = os, timedOut = true),
            browserView(MachineBrowser(enabled = true, installed = false, job = MachineJob("install", "running", step = "Downloading")), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = false, job = MachineJob("install", "running")), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = false), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = false, job = MachineJob("install", "failed", error = "boom")), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = false, job = MachineJob("install", "failed")), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = false), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = false, job = MachineJob("open", "running")), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = false, job = MachineJob("open", "done")), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = false), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = false, note = "hub note"), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, version = "0.6.2"), online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, version = "0.6.2", imported = true, analytics = "on"),
                online = true, os = os),
            browserView(MachineBrowser(enabled = true, installed = true, setUp = true, ready = true, analytics = "off"), online = true, os = os),
        )
        return listOf(
            res.getString(R.string.machines_browser_title),
            res.getString(R.string.machines_browser_switch),
            res.getString(browserSwitchDetail(os)),
        ) + views.flatMap { it.allTexts(res) }
    }

    private fun BrowserView.allTexts(res: Resources): List<String> = when (this) {
        is BrowserView.Offline -> listOf(text.resolve(res))
        is BrowserView.Installing -> listOf(text.resolve(res))
        is BrowserView.Install -> listOf(text.resolve(res), note.resolve(res))
        is BrowserView.Setup -> listOf(text.resolve(res)) + steps.map { it.text.resolve(res) }
        is BrowserView.Unready -> listOfNotNull(text.resolve(res), hint?.resolve(res))
        is BrowserView.Ready -> listOf(text.resolve(res)) + steps.map { it.text.resolve(res) }
    }

    private data class LocaleExpect(
        val darwinMissing: String,
        val darwinInstallNote: String,
        val darwinOpened: String,
        val darwinStepOpen: String,
        val darwinStepImportHas: String,
        val darwinAnalyticsOnHas: String,
        val darwinReady: String,
        val darwinReadyVersion: String,
        val windowsInstallNoteHas: String,
        val windowsStepOpenHas: String,
        val windowsHintHas: String,
        val windowsAnalyticsOnHas: String,
        val linuxGuidanceHas: List<String>,
        val linuxReady: String,
        val linuxCdpStep: String,
        val unknownMissing: String,
        val unknownInstallNoteHas: String,
    )

    private companion object {
        /** macOS-only copy that must never reach a windows, linux or unknown machine in any locale. */
        val MAC_ONLY_PHRASES = listOf(
            "Mac", "macOS", "Apple", "notariz", "Applications", "Touch ID", "Keychain", "keychain", "Screen Sharing",
            "苹果", "公证", "应用程序", "钥匙串", "屏幕共享",
            "公証", "アプリケーション", "キーチェーン", "画面共有",
        )

        val ENGLISH = LocaleExpect(
            darwinMissing = "ego lite isn't installed on this Mac yet",
            darwinInstallNote = "Downloads the installer from ego's website, checks Citro Labs' signature and Apple's notarization, then installs it in Applications.",
            darwinOpened = "ego lite is open on that Mac. Finish its first-run setup with the steps below",
            darwinStepOpen = "Tap Open ego lite. It opens on that Mac, where you do the setup",
            darwinStepImportHas = "macOS asks for the keychain password several times; enter that Mac's login password each time",
            darwinAnalyticsOnHas = "in ego lite on that Mac, open Settings › Sync and services",
            darwinReady = "Ready · the assistant can use this browser",
            darwinReadyVersion = "Ready · the assistant can use this browser · ego lite 0.6.2",
            windowsInstallNoteHas = "winget",
            windowsStepOpenHas = "Windows desktop",
            windowsHintHas = "Keep that Windows computer unlocked and signed in",
            windowsAnalyticsOnHas = "in ego lite on that Windows computer",
            linuxGuidanceHas = listOf("Chromium", "CDP", "--remote-debugging-port=<port>", "--remote-debugging-address=127.0.0.1",
                "PERSONA_BROWSER_CDP_PORT", "PERSONA_BROWSER_CDP_URL", "take over a sign-in"),
            linuxReady = "Ready · the assistant can use this Linux computer's browser",
            linuxCdpStep = "Local Chromium CDP browser is connected",
            unknownMissing = "ego lite isn't installed on this computer yet",
            unknownInstallNoteHas = "install ego lite manually",
        )

        val CHINESE = LocaleExpect(
            darwinMissing = "该 Mac 尚未安装 ego lite",
            darwinInstallNote = "从 ego 官网下载安装包，核对 Citro Labs 的签名和苹果的公证后装进「应用程序」。",
            darwinOpened = "那台 Mac 上打开了 ego lite，按下面的步骤做完首次设置",
            darwinStepOpen = "点「打开 ego lite」，它会在那台 Mac 上打开，在那台 Mac 上做设置",
            darwinStepImportHas = "macOS 会多次要钥匙串密码",
            darwinAnalyticsOnHas = "在那台 Mac 的 ego lite 里",
            darwinReady = "就绪 · 助手能用这台的浏览器",
            darwinReadyVersion = "就绪 · 助手能用这台的浏览器 · ego lite 0.6.2",
            windowsInstallNoteHas = "winget",
            windowsStepOpenHas = "Windows 电脑的桌面",
            windowsHintHas = "保持那台 Windows 电脑已解锁并已登录",
            windowsAnalyticsOnHas = "在那台 Windows 电脑的 ego lite 里",
            linuxGuidanceHas = listOf("Chromium", "CDP", "--remote-debugging-port=<port>", "--remote-debugging-address=127.0.0.1",
                "PERSONA_BROWSER_CDP_PORT", "PERSONA_BROWSER_CDP_URL", "接管登录"),
            linuxReady = "就绪 · 助手能用这台 Linux 电脑的浏览器",
            linuxCdpStep = "已连接本地 Chromium CDP 浏览器",
            unknownMissing = "这台电脑尚未安装 ego lite",
            unknownInstallNoteHas = "手动安装 ego lite",
        )

        val JAPANESE = LocaleExpect(
            darwinMissing = "この Mac にはまだ ego lite が入っていません",
            darwinInstallNote = "ego の公式サイトからインストーラをダウンロードし、Citro Labs の署名と Apple の公証を確認してから「アプリケーション」にインストールします。",
            darwinOpened = "その Mac で ego lite を開きました。以下の手順で初回設定を完了してください",
            darwinStepOpen = "「ego lite を開く」をタップすると、その Mac で開きます。設定はその Mac で行います",
            darwinStepImportHas = "macOS がキーチェーンのパスワードを何度か求める",
            darwinAnalyticsOnHas = "その Mac の ego lite で",
            darwinReady = "準備完了 · アシスタントがこのブラウザを使えます",
            darwinReadyVersion = "準備完了 · アシスタントがこのブラウザを使えます · ego lite 0.6.2",
            windowsInstallNoteHas = "winget",
            windowsStepOpenHas = "Windows コンピューターのデスクトップ",
            windowsHintHas = "その Windows コンピューターのロックを解除してサインインしたまま",
            windowsAnalyticsOnHas = "その Windows コンピューターの ego lite で",
            linuxGuidanceHas = listOf("Chromium", "CDP", "--remote-debugging-port=<port>", "--remote-debugging-address=127.0.0.1",
                "PERSONA_BROWSER_CDP_PORT", "PERSONA_BROWSER_CDP_URL", "ログインを引き継ぐ"),
            linuxReady = "準備完了 · アシスタントがこの Linux コンピューターのブラウザを使えます",
            linuxCdpStep = "ローカルの Chromium CDP ブラウザに接続済み",
            unknownMissing = "このコンピューターにはまだ ego lite が入っていません",
            unknownInstallNoteHas = "手動でインストール",
        )
    }
}
