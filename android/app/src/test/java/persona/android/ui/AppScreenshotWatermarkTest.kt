package persona.android.ui

import android.app.Application
import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Color
import android.os.Build
import androidx.activity.ComponentActivity
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.Text
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.isDialog
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.RuleChain
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import org.robolectric.shadows.ShadowSystemClock
import persona.core.designsystem.AppOverlayWindowRegistry
import persona.core.designsystem.AppStyle
import persona.core.designsystem.AppStyleStore
import persona.core.designsystem.JFullScreen
import persona.core.designsystem.LocalAppOverlayWindowRegistry
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.PhoneScreenshotStatusBarLayout
import persona.core.designsystem.StatusBarRectDp
import java.io.File
import java.time.Duration

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(application = Application::class, sdk = [35], qualifiers = "zh-w412dp-h915dp-xhdpi")
class AppScreenshotWatermarkTest {
    private val rule = createComposeRule()
    @get:Rule val host = RuleChain.outerRule(ComponentActivityHostRule()).around(rule)

    private val context: Context get() = ApplicationProvider.getApplicationContext()

    private class FakeAppScreenCaptureObserver : AppScreenCaptureObserver {
        private val active = mutableListOf<() -> Unit>()
        var registerCount = 0
        var unregisterCount = 0

        val activeCount: Int get() = active.size

        override fun register(onCapture: () -> Unit): AutoCloseable {
            registerCount++
            active += onCapture
            var closed = false
            return AutoCloseable {
                if (!closed) {
                    closed = true
                    unregisterCount++
                    active.remove(onCapture)
                }
            }
        }

        fun fireCapture() {
            active.toList().forEach { it() }
        }
    }

    @Before fun resetPrefs() {
        context.getSharedPreferences("persona-appearance", Context.MODE_PRIVATE).edit().clear().commit()
        AppScreenshotWatermarkRenderer.outputFolder(context).deleteRecursively()
    }

    @Test fun observerDoesNotRegisterWhenSettingIsOffOrStoreMissingOrBlocked() {
        val store = AppStyleStore(context)
        val observer = FakeAppScreenCaptureObserver()
        var blocked by mutableStateOf(false)

        rule.setContent {
            CompositionLocalProvider(
                LocalAppStyleStore provides store,
                LocalAppScreenCaptureObserver provides observer,
                LocalAppWindowCapturer provides AppWindowCapturer { null },
            ) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    AppScreenshotWatermarkHost(blocked = blocked)
                }
            }
        }
        rule.waitForIdle()
        // Default off: never registers.
        assertEquals(0, observer.registerCount)
        assertEquals(0, observer.activeCount)

        // Turning the switch on registers once.
        rule.runOnIdle { store.setScreenshotBannerEnabled(true) }
        rule.waitForIdle()
        assertEquals(1, observer.registerCount)
        assertEquals(1, observer.activeCount)

        // Blocking (e.g. automation mode) unregisters cleanly.
        rule.runOnIdle { blocked = true }
        rule.waitForIdle()
        assertEquals(0, observer.activeCount)
        assertEquals(1, observer.unregisterCount)

        // Unblocking re-registers; turning setting off unregisters again.
        rule.runOnIdle { blocked = false }
        rule.waitForIdle()
        assertEquals(1, observer.activeCount)

        rule.runOnIdle { store.setScreenshotBannerEnabled(false) }
        rule.waitForIdle()
        assertEquals(0, observer.activeCount)
    }

    @Test fun capturesAnyMobilePageAndCompositesCenteredStatusBarWatermarkWithoutAlteringTopBar() {
        val store = AppStyleStore(context).apply { setScreenshotBannerEnabled(true) }
        val observer = FakeAppScreenCaptureObserver()
        val density = 2f
        val widthPx = (412 * density).toInt()
        val heightPx = (915 * density).toInt()
        val slot = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 36f,
        )!!
        val capturer = AppWindowCapturer {
            // Simulate a non-chat mobile page (e.g., Agents / Settings / Inbox) with a white status bar
            // and a distinct colored top bar below y = 36dp (72px) that must stay completely untouched.
            val bmp = Bitmap.createBitmap(widthPx, heightPx, Bitmap.Config.ARGB_8888)
            val canvas = Canvas(bmp)
            canvas.drawColor(Color.WHITE)
            val topBarPaint = android.graphics.Paint().apply { color = Color.rgb(30, 80, 160) }
            canvas.drawRect(0f, 36f * density, widthPx.toFloat(), 92f * density, topBarPaint)
            AppWindowCapture(bitmap = bmp, density = density, slot = slot)
        }

        val sharedFiles = mutableListOf<File>()
        val saved = CompletableDeferred<ByteArray>()

        rule.setContent {
            CompositionLocalProvider(
                LocalAppStyleStore provides store,
                LocalAppScreenCaptureObserver provides observer,
                LocalAppWindowCapturer provides capturer,
            ) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        Text("Agents / Inbox / Settings")
                        AppScreenshotWatermarkHost(
                            blocked = false,
                            onShareFiles = { files ->
                                sharedFiles += files
                                true
                            },
                            onSaveBytes = { bytes ->
                                saved.complete(bytes)
                                true
                            },
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        assertEquals(1, observer.activeCount)

        rule.runOnIdle { observer.fireCapture() }
        awaitWatermarkReady()

        rule.onNodeWithTag("app-screenshot-watermark-overlay").assertIsDisplayed()
        rule.onNodeWithTag("app-screenshot-watermark-share").performClick()
        assertEquals(1, sharedFiles.size)
        val outFile = sharedFiles.single()
        assertTrue(outFile.isFile)
        assertTrue(outFile.length() > 0L)

        // Inspect composed PNG pixels:
        // 1) Centered status-bar slot now contains non-white watermark pixels.
        // 2) Original page top bar below the status bar stays pure intact blue.
        val decoded = BitmapFactory.decodeFile(outFile.absolutePath)
        assertNotNull(decoded)
        try {
            assertEquals(widthPx, decoded.width)
            assertEquals(heightPx, decoded.height)
            val slotPx = slot.toPixelRect(density, widthPx, heightPx)
            var watermarkInkPixels = 0
            for (y in slotPx.top until slotPx.bottom) {
                for (x in slotPx.left until slotPx.right) {
                    if (decoded.getPixel(x, y) != Color.WHITE) {
                        watermarkInkPixels++
                    }
                }
            }
            assertTrue("Expected visible watermark pixels inside status-bar slot", watermarkInkPixels > 20)

            // Left clock reserve and right battery reserve stay completely untouched white.
            assertEquals(Color.WHITE, decoded.getPixel(16, (slotPx.top + slotPx.bottom) / 2))
            assertEquals(Color.WHITE, decoded.getPixel(widthPx - 16, (slotPx.top + slotPx.bottom) / 2))

            // Original app top bar below the status bar (y = 50dp = 100px) is preserved pixel-for-pixel.
            assertEquals(Color.rgb(30, 80, 160), decoded.getPixel(widthPx / 2, (50f * density).toInt()))
        } finally {
            decoded.recycle()
        }

        // Save delivers valid PNG bytes.
        rule.onNodeWithTag("app-screenshot-watermark-save").performClick()
        val savedBytes = runBlocking { saved.await() }
        assertTrue(savedBytes.size > 16)
        assertEquals(0x89.toByte(), savedBytes[0])
        assertEquals('P'.code.toByte(), savedBytes[1])

        // Dismiss removes the floating bar cleanly.
        rule.onNodeWithTag("app-screenshot-watermark-dismiss").performClick()
        rule.waitForIdle()
        rule.onNodeWithTag("app-screenshot-watermark-overlay").assertDoesNotExist()
    }

    @Test fun skipsSilentlyWhenWindowHasNoSafeStatusBarSlotSuchAsLandscapeOrTablet() {
        val store = AppStyleStore(context).apply { setScreenshotBannerEnabled(true) }
        val observer = FakeAppScreenCaptureObserver()
        var captureCalls = 0
        val capturer = AppWindowCapturer {
            captureCalls++
            // Simulate landscape / tablet where PhoneScreenshotStatusBarLayout.slot(...) returned null.
            null
        }

        rule.setContent {
            CompositionLocalProvider(
                LocalAppStyleStore provides store,
                LocalAppScreenCaptureObserver provides observer,
                LocalAppWindowCapturer provides capturer,
            ) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    AppScreenshotWatermarkHost(blocked = false)
                }
            }
        }
        rule.waitForIdle()
        rule.runOnIdle { observer.fireCapture() }
        awaitCondition { captureCalls == 1 }
        rule.waitForIdle()
        rule.onNodeWithTag("app-screenshot-watermark-overlay").assertDoesNotExist()
    }

    private fun awaitWatermarkReady() {
        rule.mainClock.advanceTimeBy(100)
        rule.waitForIdle()
        rule.waitUntil(timeoutMillis = 15_000) {
            // Robolectric only runs View.draw (and thus GraphicsLayer.record) when a draw pass runs.
            val ready = rule.onAllNodes(
                hasTestTag("app-screenshot-watermark-share"),
                useUnmergedTree = true,
            ).fetchSemanticsNodes().isNotEmpty()
            if (!ready) {
                try {
                    rule.onRoot().captureToImage()
                } catch (_: Throwable) {
                    // Stage transitioning; retry on next tick.
                }
            }
            ready
        }
        rule.waitForIdle()
    }

    private fun awaitCondition(condition: () -> Boolean) {
        val deadline = System.currentTimeMillis() + 10_000L
        while (System.currentTimeMillis() < deadline) {
            rule.waitForIdle()
            if (condition()) return
            Thread.sleep(25)
        }
        assertTrue("Condition did not settle within 10s", condition())
    }

    @Test fun centeredPunchHoleCompositesWatermarkIntoBelowCutoutSafeBand() {
        val density = 2f
        val widthPx = (412 * density).toInt()
        val heightPx = (915 * density).toInt()
        val centerCutout = StatusBarRectDp(left = 192f, top = 6f, right = 220f, bottom = 32f)
        val slot = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 48f,
            cutoutTopDp = 48f,
            cutoutRectsDp = listOf(centerCutout),
        )!!

        val windowBmp = Bitmap.createBitmap(widthPx, heightPx, Bitmap.Config.ARGB_8888).apply {
            eraseColor(Color.WHITE)
        }
        val lockupBmp = Bitmap.createBitmap(240, 32, Bitmap.Config.ARGB_8888).apply {
            eraseColor(Color.DKGRAY)
        }
        val folder = AppScreenshotWatermarkRenderer.outputFolder(context)
        val output = runBlocking {
            AppScreenshotWatermarkRenderer.writeWatermarkedScreenshot(
                windowBitmap = windowBmp,
                lockupBitmap = lockupBmp,
                density = density,
                slot = slot,
                folder = folder,
            )
        }
        windowBmp.recycle()
        lockupBmp.recycle()

        val decoded = BitmapFactory.decodeFile(output.file.absolutePath)
        assertNotNull(decoded)
        try {
            // Cutout region remains untouched white.
            assertEquals(Color.WHITE, decoded.getPixel((206 * density).toInt(), (18 * density).toInt()))
            // Below-cutout safe band received the watermark.
            val slotPx = slot.toPixelRect(density, widthPx, heightPx)
            assertNotEquals(Color.WHITE, decoded.getPixel(slotPx.centerX, slotPx.centerY))
        } finally {
            decoded.recycle()
        }
    }

    @Test fun fullScreenDialogHostsShareSaveOverlayInDialogWindowAndRecapturesWithoutPreviousBar() {
        val store = AppStyleStore(context).apply { setScreenshotBannerEnabled(true) }
        val observer = FakeAppScreenCaptureObserver()
        val overlayRegistry = AppOverlayWindowRegistry()
        val density = 2f
        val widthPx = (412 * density).toInt()
        val heightPx = (915 * density).toInt()
        val slot = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 36f,
        )!!
        var overlayVisibleDuringCapture = false
        var captureCount = 0
        val capturer = AppWindowCapturer {
            captureCount++
            // On a second screenshot while the first Share/Save bar was visible, the bar must have
            // already left the composition/frame tree before capture() runs.
            val nodes = rule.onAllNodes(hasTestTag("app-screenshot-watermark-overlay"), useUnmergedTree = true)
                .fetchSemanticsNodes()
            if (nodes.isNotEmpty()) {
                overlayVisibleDuringCapture = true
            }
            val bmp = Bitmap.createBitmap(widthPx, heightPx, Bitmap.Config.ARGB_8888).apply {
                eraseColor(Color.BLACK)
            }
            AppWindowCapture(bitmap = bmp, density = density, slot = slot, darkOverride = true)
        }
        val sharedFiles = mutableListOf<File>()

        rule.setContent {
            CompositionLocalProvider(
                LocalAppStyleStore provides store,
                LocalAppOverlayWindowRegistry provides overlayRegistry,
                LocalAppScreenCaptureObserver provides observer,
                LocalAppWindowCapturer provides capturer,
            ) {
                PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                    Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                        Text("Base Activity Page")
                        JFullScreen(onDismiss = {}) {
                            Text("Full-Screen Viewer / Search / Reader")
                        }
                        AppScreenshotWatermarkHost(
                            blocked = false,
                            onShareFiles = { files ->
                                sharedFiles += files
                                true
                            },
                        )
                    }
                }
            }
        }
        rule.waitForIdle()
        assertNotNull(overlayRegistry.topEntry)
        assertTrue(overlayRegistry.topEntry!!.fullScreen)

        // First screenshot over JFullScreen: Share/Save bar must be hosted inside the Dialog window.
        rule.runOnIdle { observer.fireCapture() }
        awaitWatermarkReady()
        rule.onNode(
            hasTestTag("app-screenshot-watermark-overlay") and hasAnyAncestor(isDialog()),
            useUnmergedTree = true,
        ).assertIsDisplayed()
        rule.onNode(
            hasTestTag("app-screenshot-watermark-share") and hasAnyAncestor(isDialog()),
            useUnmergedTree = true,
        ).performClick()
        assertEquals(1, sharedFiles.size)

        // Second screenshot while the first bar is still showing (past debounce window):
        // the previous bar must be hidden and flushed across frames before capture() executes.
        ShadowSystemClock.advanceBy(Duration.ofMillis(1_000))
        rule.runOnIdle { observer.fireCapture() }
        awaitCondition { captureCount == 2 }
        awaitWatermarkReady()
        assertFalse(
            "Previous Share/Save overlay must be removed from the frame before the second capture",
            overlayVisibleDuringCapture,
        )
    }

    @Test fun activityObserverDegradesSafelyBelowApi34() {
        val activity = Robolectric.buildActivity(ComponentActivity::class.java).setup().get()
        val observer = ActivityAppScreenCaptureObserver(activity, sdkInt = Build.VERSION_CODES.TIRAMISU)
        val handle = observer.register { error("Should not fire on API 33") }
        handle.close()
        assertFalse(activity.isFinishing)
    }
}
